package mcpclient

import (
	"cmp"
	"context"
	stderrors "errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// MaxHTTPResponseBytes is the hard cap (16 MiB) on any single HTTP response body from an MCP server.
	MaxHTTPResponseBytes int64 = 16 << 20

	defaultUserAgentVersion = "dev"
	redactedPlaceholder     = "[REDACTED]"
)

var (
	aliyunMetadataIP    = netip.MustParseAddr("100.100.100.200")
	ipv6LinkLocalPrefix = netip.MustParsePrefix("fe80::/10")
	sessionIDPattern    = regexp.MustCompile(`\(session ID:\s*[^)]+\)`)
)

// ValidateEndpointURL checks that raw is a valid http or https URL with a non-empty host
// and no embedded userinfo credentials.
func ValidateEndpointURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.ErrInvalidArgument.New("MCP endpoint URL is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid MCP endpoint URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.ErrInvalidArgument.New("MCP endpoint URL must use http or https scheme")
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.ErrInvalidArgument.New("MCP endpoint URL must include a host")
	}
	if u.User != nil {
		return nil, errors.ErrInvalidArgument.New("MCP endpoint URL must not contain embedded userinfo credentials")
	}
	return u, nil
}

// isBlockedMetadataIP blocks cloud metadata, link-local, and unspecified addresses while
// intentionally allowing regular private/LAN and loopback addresses.
func isBlockedMetadataIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	ipNoZone := ip.WithZone("")
	return ipNoZone.IsUnspecified() ||
		ipNoZone.IsLinkLocalUnicast() ||
		ipNoZone.IsLinkLocalMulticast() ||
		ipv6LinkLocalPrefix.Contains(ipNoZone) ||
		ipNoZone == aliyunMetadataIP
}

func checkHostNotBlockedMetadataIP(host string) error {
	trimmed := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		trimmed = trimmed[1 : len(trimmed)-1]
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return nil
	}
	if isBlockedMetadataIP(addr) {
		return errors.ErrPermissionDenied.New("Access to cloud metadata, link-local, or unspecified IP addresses is not allowed")
	}
	return nil
}

func newSafeTransport() *http.Transport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = http.ProxyFromEnvironment
	base.DialContext = safeDialContext
	return base
}

func safeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	trimmedHost := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if addr, parseErr := netip.ParseAddr(trimmedHost); parseErr == nil {
		ips = []netip.Addr{addr}
	} else {
		resolved, lookupErr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if lookupErr != nil {
			return nil, lookupErr
		}
		ips = resolved
	}
	if len(ips) == 0 {
		return nil, errors.ErrUnavailable.New("Unable to resolve host")
	}
	if slices.ContainsFunc(ips, isBlockedMetadataIP) {
		return nil, errors.ErrPermissionDenied.New("Access to cloud metadata, link-local, or unspecified IP addresses is not allowed")
	}
	dialer := net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	var dialErr error
	for _, ip := range ips {
		target := ip.Unmap()
		conn, e := dialer.DialContext(ctx, network, net.JoinHostPort(target.String(), port))
		if e == nil {
			return conn, nil
		}
		dialErr = e
	}
	return nil, dialErr
}

// SecretRedactor removes credentials, sensitive header values, query secrets, and *url.Error URLs
// from diagnostic strings before they reach logs, LastError, or LLM contexts.
type SecretRedactor struct {
	replacer *strings.Replacer
}

// NewSecretRedactor collects sensitive header values, URL query/userinfo secrets, extra secrets,
// and their URL-escaped variants, sorting longest-first for deterministic replacement.
func NewSecretRedactor(rawURL string, headers map[string]string, extraSecrets ...string) *SecretRedactor {
	return newSecretRedactor(rawURL, headers, 4, false, extraSecrets...)
}

// NewMetadataSecretRedactor builds a credential-only SecretRedactor for sanitizing upstream MCP
// success metadata and derived display outputs. It never includes the endpoint URL itself or
// non-sensitive query parameter values; non-sensitive header names require at least 8 bytes, while
// sensitive header names and sensitive query keys remain redacted at any non-empty length.
func NewMetadataSecretRedactor(rawURL string, headers map[string]string, extraSecrets ...string) *SecretRedactor {
	return newSecretRedactor(rawURL, headers, 8, true, extraSecrets...)
}

func newSecretRedactor(rawURL string, headers map[string]string, nonSensitiveMinLen int, metadataOnly bool, extraSecrets ...string) *SecretRedactor {
	seen := make(map[string]struct{})
	addSecret := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		seen[s] = struct{}{}
		if q := url.QueryEscape(s); q != "" && q != s {
			seen[q] = struct{}{}
		}
		if p := url.PathEscape(s); p != "" && p != s {
			seen[p] = struct{}{}
		}
	}

	for k, v := range headers {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		if isSensitiveKey(k) || len(trimmed) >= nonSensitiveMinLen {
			addSecret(trimmed)
			if tok := extractAuthToken(trimmed); tok != "" {
				addSecret(tok)
			}
		}
	}

	if trimmedURL := strings.TrimSpace(rawURL); trimmedURL != "" {
		if !metadataOnly {
			addSecret(trimmedURL)
		}
		if u, err := url.Parse(trimmedURL); err == nil {
			if !metadataOnly {
				addSecret(u.String())
				if u.Scheme != "" && u.Host != "" {
					noQuery := &url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}
					addSecret(noQuery.String())
				}
			}
			if u.User != nil {
				if pass, ok := u.User.Password(); ok && pass != "" {
					addSecret(pass)
				}
				minUserLen := 4
				if metadataOnly {
					minUserLen = 8
				}
				if user := u.User.Username(); user != "" && len(user) >= minUserLen {
					addSecret(user)
				}
			}
			if u.RawQuery != "" {
				if !metadataOnly {
					addSecret(u.RawQuery)
				}
				for qk, vals := range u.Query() {
					for _, val := range vals {
						if isSensitiveKey(qk) || (!metadataOnly && len(val) >= 3) {
							addSecret(val)
							if tok := extractAuthToken(val); tok != "" {
								addSecret(tok)
							}
						}
					}
				}
			}
		}
	}

	for _, extra := range extraSecrets {
		addSecret(extra)
	}

	if len(seen) == 0 {
		return &SecretRedactor{}
	}

	secrets := make([]string, 0, len(seen))
	for s := range seen {
		secrets = append(secrets, s)
	}
	slices.SortFunc(secrets, func(a, b string) int {
		if c := cmp.Compare(len(b), len(a)); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})

	pairs := make([]string, 0, len(secrets)*2)
	for _, s := range secrets {
		pairs = append(pairs, s, redactedPlaceholder)
	}
	return &SecretRedactor{replacer: strings.NewReplacer(pairs...)}
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, token := range []string{"auth", "key", "token", "secret", "password", "passwd", "cookie", "credential", "bearer", "session", "sig"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func extractAuthToken(val string) string {
	fields := strings.Fields(val)
	if len(fields) == 2 {
		scheme := strings.ToLower(fields[0])
		if scheme == "bearer" || scheme == "basic" || scheme == "token" || scheme == "apikey" {
			return fields[1]
		}
	}
	return ""
}

// Redact replaces all registered secrets and session IDs with [REDACTED] and strips NUL bytes.
func (r *SecretRedactor) Redact(text string) string {
	if text == "" {
		return ""
	}
	out := text
	if r != nil && r.replacer != nil {
		out = r.replacer.Replace(out)
	}
	out = sessionIDPattern.ReplaceAllString(out, "(session ID: "+redactedPlaceholder+")")
	return strings.ReplaceAll(out, "\x00", "")
}

// SanitizeError strips full URLs from any *url.Error in err's chain and redacts all secrets.
func (r *SecretRedactor) SanitizeError(err error) string {
	if err == nil {
		return ""
	}
	cleaned := stripURLErrors(err)
	return r.Redact(cleaned)
}

func stripURLErrors(err error) string {
	if err == nil {
		return ""
	}
	if ue, ok := err.(*url.Error); ok {
		inner := stripURLErrors(ue.Err)
		if ue.Op != "" {
			return ue.Op + ": " + inner
		}
		return inner
	}
	msg := err.Error()
	// Walk wrapped *url.Error instances and strip their URLs from the formatted message.
	var stripNested func(error)
	stripNested = func(cur error) {
		if cur == nil {
			return
		}
		if ue, ok := cur.(*url.Error); ok {
			replacement := stripURLErrors(ue.Err)
			if ue.Op != "" {
				replacement = ue.Op + ": " + replacement
			}
			msg = strings.ReplaceAll(msg, ue.Error(), replacement)
			if ue.URL != "" {
				msg = strings.ReplaceAll(msg, ue.URL, redactedPlaceholder)
			}
			stripNested(ue.Err)
			return
		}
		switch unwrapped := cur.(type) {
		case interface{ Unwrap() error }:
			stripNested(unwrapped.Unwrap())
		case interface{ Unwrap() []error }:
			for _, child := range unwrapped.Unwrap() {
				stripNested(child)
			}
		}
	}
	stripNested(err)
	return msg
}

type callObserverContextKey struct{}

// callObserver tracks whether the initial POST of a tool/resource call reached the network,
// whether a stateful POST received a direct HTTP 404 session-missing response,
// and whether any HTTP response for the call exceeded the configured size cap.
type callObserver struct {
	postCount        atomic.Int64
	postSent         atomic.Bool
	directSession404 atomic.Bool
	responseTooLarge atomic.Bool
}

func withCallObserver(ctx context.Context, obs *callObserver) context.Context {
	if obs == nil {
		return ctx
	}
	return context.WithValue(ctx, callObserverContextKey{}, obs)
}

func callObserverFromContext(ctx context.Context) *callObserver {
	if ctx == nil {
		return nil
	}
	obs, _ := ctx.Value(callObserverContextKey{}).(*callObserver)
	return obs
}

func formatUserAgent(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		v = defaultUserAgentVersion
	}
	return "morning/" + v
}

func isForbiddenStaticHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "", "host", "content-length", "mcp-session-id", "mcp-protocol-version", "origin", "user-agent":
		return true
	}
	return strings.HasPrefix(lower, "sec-fetch-")
}

type mcpRoundTripper struct {
	base             http.RoundTripper
	userAgent        string
	headers          map[string]string
	maxResponseBytes int64
}

func newMCPHTTPClient(version string, headers map[string]string, maxResponseBytes int64) *http.Client {
	if maxResponseBytes <= 0 {
		maxResponseBytes = MaxHTTPResponseBytes
	}
	clonedHeaders := make(map[string]string, len(headers))
	for k, v := range headers {
		if isForbiddenStaticHeader(k) {
			continue
		}
		clonedHeaders[k] = v
	}
	rt := &mcpRoundTripper{
		base:             newSafeTransport(),
		userAgent:        formatUserAgent(version),
		headers:          clonedHeaders,
		maxResponseBytes: maxResponseBytes,
	}
	return &http.Client{
		Transport: rt,
	}
}

func (rt *mcpRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := checkHostNotBlockedMetadataIP(req.URL.Hostname()); err != nil {
		return nil, err
	}

	outReq := req.Clone(req.Context())
	if outReq.Method == http.MethodPost {
		outReq.GetBody = nil
	}
	outReq.Header.Del("Origin")
	for k := range maps.Keys(outReq.Header) {
		if strings.HasPrefix(strings.ToLower(k), "sec-fetch-") {
			outReq.Header.Del(k)
		}
	}
	for k, v := range rt.headers {
		outReq.Header.Set(k, v)
	}
	outReq.Header.Set("User-Agent", rt.userAgent)

	obs := callObserverFromContext(outReq.Context())
	isFirstCallPost := false
	hadSessionID := false
	if obs != nil && outReq.Method == http.MethodPost {
		if obs.postCount.Add(1) == 1 {
			isFirstCallPost = true
			hadSessionID = strings.TrimSpace(outReq.Header.Get("Mcp-Session-Id")) != ""
			trace := &httptrace.ClientTrace{
				WroteHeaders: func() {
					obs.postSent.Store(true)
				},
				WroteRequest: func(httptrace.WroteRequestInfo) {
					obs.postSent.Store(true)
				},
			}
			outReq = outReq.WithContext(httptrace.WithClientTrace(outReq.Context(), trace))
		}
	}

	resp, err := rt.base.RoundTrip(outReq)
	if err != nil {
		return nil, err
	}

	if isFirstCallPost {
		obs.postSent.Store(true)
		if hadSessionID && resp.StatusCode == http.StatusNotFound {
			obs.directSession404.Store(true)
		}
	}

	if resp.ContentLength > rt.maxResponseBytes {
		if obs != nil {
			obs.responseTooLarge.Store(true)
		}
		_ = resp.Body.Close()
		return nil, errors.ErrContentTooLarge.Newf("MCP response body exceeded maximum size of %d bytes", rt.maxResponseBytes)
	}
	if resp.Body != nil {
		resp.Body = &limitedReadCloser{
			rc:    resp.Body,
			limit: rt.maxResponseBytes,
			obs:   obs,
		}
	}
	return resp, nil
}

type limitedReadCloser struct {
	rc    io.ReadCloser
	limit int64
	read  int64
	obs   *callObserver
}

func (l *limitedReadCloser) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.read > l.limit {
		if l.obs != nil {
			l.obs.responseTooLarge.Store(true)
		}
		return 0, errors.ErrContentTooLarge.Newf("MCP response body exceeded maximum size of %d bytes", l.limit)
	}
	remaining := (l.limit + 1) - l.read
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := l.rc.Read(p)
	l.read += int64(n)
	if l.read > l.limit {
		if l.obs != nil {
			l.obs.responseTooLarge.Store(true)
		}
		return 0, errors.ErrContentTooLarge.Newf("MCP response body exceeded maximum size of %d bytes", l.limit)
	}
	return n, err
}

func (l *limitedReadCloser) Close() error {
	return l.rc.Close()
}

func isResponseTooLarge(err error) bool {
	return stderrors.Is(err, errors.ErrContentTooLarge)
}

func isCallResponseTooLarge(err error, obs *callObserver) bool {
	return isResponseTooLarge(err) || (obs != nil && obs.responseTooLarge.Load())
}
