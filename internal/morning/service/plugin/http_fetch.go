package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxHTTPFetchRequestBytes    = 512 << 10 // 512 KiB
	maxHTTPFetchResponseBytes   = 1 << 20   // 1 MiB
	defaultHTTPFetchTimeout     = 30 * time.Second
	maxHTTPFetchTimeout         = 60 * time.Second
	maxHTTPFetchRedirects       = 5
	maxPluginHTTPRecordsPerPkg  = 100
	maxPluginHTTPPackages       = 128
	maxPluginHTTPRecordURLBytes = 2048
	maxPluginHTTPErrorMsgBytes  = 512
	redactedHTTPPlaceholder     = "[REDACTED]"
)

var errHTTPTooManyRedirects = stderrors.New("stopped after 5 redirects")
var errHTTPRedirectInvalid = stderrors.New("invalid redirect target")

type httpFetchInput struct {
	URL       string            `json:"url"`
	Method    string            `json:"method,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      string            `json:"body,omitempty"`
	TimeoutMs *int64            `json:"timeoutMs,omitempty"`
}

type httpFetchError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type httpFetchResult struct {
	OK      bool              `json:"ok"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	Error   *httpFetchError   `json:"error,omitempty"`
}

type pluginHTTPRing struct {
	entries  []model.PluginHTTPRecord
	nextSeq  int64
	lastUsed time.Time
}

// newPluginHTTPTransport builds a standard http.Transport honoring ProxyFromEnvironment
// while permitting private/LAN destinations (SPEC §4.1 & §5.3).
func newPluginHTTPTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr := base.Clone()
		tr.Proxy = http.ProxyFromEnvironment
		return tr
	}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
	}
}

func sameOriginHost(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// stripCrossHostRedirectCredentials removes credential headers whenever a redirect target
// differs in scheme or host:port from the initial request via[0].URL.
func stripCrossHostRedirectCredentials(nextReq *http.Request, via []*http.Request) {
	if len(via) > 0 && !sameOriginHost(nextReq.URL, via[0].URL) {
		nextReq.Header.Del("Authorization")
		nextReq.Header.Del("Proxy-Authorization")
		nextReq.Header.Del("Cookie")
	}
}

func (s *Service) fetchTransport() http.RoundTripper {
	if s.httpFetchTransport != nil {
		return s.httpFetchTransport
	}
	s.httpTransportMu.Lock()
	defer s.httpTransportMu.Unlock()
	if s.sharedHTTPTr == nil {
		s.sharedHTTPTr = newPluginHTTPTransport()
	}
	return s.sharedHTTPTr
}

func validateHTTPFetchURL(raw string) (*url.URL, error) {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return nil, errors.ErrInvalidArgument.New("http.fetch url must be a valid http:// or https:// URL")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.ErrInvalidArgument.New("http.fetch url must use http:// or https:// with a host")
	}
	if u.User != nil {
		return nil, errors.ErrInvalidArgument.New("http.fetch url must not include userinfo")
	}
	return u, nil
}

func scrubPluginSecrets(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, secret, redactedHTTPPlaceholder)
	}
	return text
}

func classifyHTTPFetchError(err error) (string, string) {
	if err == nil {
		return "", ""
	}
	if stderrors.Is(err, errHTTPTooManyRedirects) {
		return "too_many_redirects", "HTTP request exceeded maximum of 5 redirects"
	}
	if stderrors.Is(err, errHTTPRedirectInvalid) {
		return "invalid_redirect", "HTTP redirect target must use http:// or https:// without userinfo"
	}
	if stderrors.Is(err, context.DeadlineExceeded) {
		return "timeout", "HTTP request timed out"
	}
	if netErr, ok := stderrors.AsType[net.Error](err); ok && netErr.Timeout() {
		return "timeout", "HTTP request timed out"
	}
	if _, ok := stderrors.AsType[*net.DNSError](err); ok {
		return "dns_error", err.Error()
	}
	if urlErr, ok := stderrors.AsType[*url.Error](err); ok {
		if urlErr.Timeout() || stderrors.Is(urlErr.Err, context.DeadlineExceeded) {
			return "timeout", "HTTP request timed out"
		}
		if _, isDNS := stderrors.AsType[*net.DNSError](urlErr.Err); isDNS {
			return "dns_error", urlErr.Err.Error()
		}
		if stderrors.Is(urlErr.Err, errHTTPTooManyRedirects) {
			return "too_many_redirects", "HTTP request exceeded maximum of 5 redirects"
		}
		if stderrors.Is(urlErr.Err, errHTTPRedirectInvalid) {
			return "invalid_redirect", "HTTP redirect target must use http:// or https:// without userinfo"
		}
		return "network_error", urlErr.Err.Error()
	}
	return "network_error", err.Error()
}

func (s *Service) recordHTTPRecord(pkg string, rec model.PluginHTTPRecord) {
	if s == nil || !id.ValidPackageName(pkg) {
		return
	}
	if len(rec.URL) > maxPluginHTTPRecordURLBytes {
		rec.URL = rec.URL[:maxPluginHTTPRecordURLBytes]
	}
	if len(rec.ErrorMessage) > maxPluginHTTPErrorMsgBytes {
		rec.ErrorMessage = rec.ErrorMessage[:maxPluginHTTPErrorMsgBytes]
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if rec.Timestamp.IsZero() {
		rec.Timestamp = nowFn().UTC()
	}
	s.httpRecordMu.Lock()
	defer s.httpRecordMu.Unlock()
	if s.httpRecords == nil {
		s.httpRecords = make(map[string]*pluginHTTPRing)
	}
	ring := s.httpRecords[pkg]
	if ring == nil {
		if len(s.httpRecords) >= maxPluginHTTPPackages {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, r := range s.httpRecords {
				if first || r.lastUsed.Before(oldestTime) {
					oldestKey = k
					oldestTime = r.lastUsed
					first = false
				}
			}
			if oldestKey != "" {
				delete(s.httpRecords, oldestKey)
			}
		}
		ring = &pluginHTTPRing{}
		s.httpRecords[pkg] = ring
	}
	ring.nextSeq++
	rec.Seq = ring.nextSeq
	ring.lastUsed = rec.Timestamp
	ring.entries = append(ring.entries, rec)
	if len(ring.entries) > maxPluginHTTPRecordsPerPkg {
		excess := len(ring.entries) - maxPluginHTTPRecordsPerPkg
		ring.entries = slices.Clone(ring.entries[excess:])
	}
}

func (s *Service) clearHTTPRecords(pkg string) {
	s.httpRecordMu.Lock()
	delete(s.httpRecords, pkg)
	s.httpRecordMu.Unlock()
}

// ListHTTPRecords returns recent sanitized HTTP fetch records for pkg (newest first).
func (s *Service) ListHTTPRecords(ctx context.Context, name string, limit int) ([]model.PluginHTTPRecord, error) {
	if _, _, err := s.adminContext(ctx); err != nil {
		return nil, err
	}
	if !id.ValidPackageName(name) {
		return nil, errors.ErrInvalidArgument.New("Invalid plugin package name: " + name)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > maxPluginHTTPRecordsPerPkg {
		limit = maxPluginHTTPRecordsPerPkg
	}
	s.httpRecordMu.Lock()
	defer s.httpRecordMu.Unlock()
	ring := s.httpRecords[name]
	if ring == nil || len(ring.entries) == 0 {
		return []model.PluginHTTPRecord{}, nil
	}
	n := min(limit, len(ring.entries))
	out := make([]model.PluginHTTPRecord, 0, n)
	for i := len(ring.entries) - 1; i >= len(ring.entries)-n; i-- {
		out = append(out, ring.entries[i])
	}
	return out, nil
}

// ResolveHTTPFetch handles morning.http.fetch(url, options?) for installed/built-in plugins declaring "net".
func (s *Service) ResolveHTTPFetch(ctx context.Context, name string, args jsontext.Value) (runtime.Operation, error) {
	if name != "http.fetch" {
		return runtime.Operation{}, errors.ErrNotFound
	}
	pkg := pluginCallerPackage(ctx)
	if pkg == "" {
		return runtime.Operation{}, agenttool.Deny("http.fetch requires an installed plugin function or hook")
	}

	var in httpFetchInput
	if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
		return runtime.Operation{}, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid http.fetch arguments"))
	}

	method := strings.ToUpper(strings.TrimSpace(cmp.Or(in.Method, http.MethodGet)))
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead:
	default:
		return runtime.Operation{}, agenttool.Correctable(errors.ErrInvalidArgument.New("http.fetch method must be GET, POST, PUT, PATCH, DELETE, or HEAD"))
	}
	readOnly := method == http.MethodGet || method == http.MethodHead

	op := runtime.Operation{ReadOnly: readOnly}
	if err := s.catalog.CheckCall(ctx, name, readOnly); err != nil {
		return op, err
	}

	parsedURL, err := validateHTTPFetchURL(in.URL)
	if err != nil {
		return op, agenttool.Correctable(err)
	}
	if len(in.Body) > maxHTTPFetchRequestBytes {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("http.fetch request body exceeds 512 KiB limit"))
	}
	if readOnly && in.Body != "" {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("http.fetch GET and HEAD requests cannot include a body"))
	}
	for k, v := range in.Headers {
		if strings.TrimSpace(k) == "" || strings.ContainsAny(k, "\x00\r\n:") || strings.ContainsAny(v, "\x00\r\n") {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid http.fetch request header: " + k))
		}
	}
	timeout := defaultHTTPFetchTimeout
	if in.TimeoutMs != nil {
		if *in.TimeoutMs <= 0 || *in.TimeoutMs > int64(maxHTTPFetchTimeout/time.Millisecond) {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("http.fetch timeoutMs must be between 1 and 60000"))
		}
		timeout = time.Duration(*in.TimeoutMs) * time.Millisecond
	}

	var secrets []string
	if scope := activePluginScopeFrom(ctx); scope != nil {
		secrets = scope.secretValues
	}

	bodyLen := len(in.Body)
	op.WriteCharge = &bodyLen

	var auditSummary string
	var clearWrite bool

	op.FormatAuditOutput = func(jsontext.Value) string {
		return auditSummary
	}
	op.ClearWriteAttempted = func() bool {
		return clearWrite
	}

	op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
		clock := s.now
		if clock == nil {
			clock = time.Now
		}
		start := clock()

		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		var bodyReader io.Reader
		if in.Body != "" {
			bodyReader = strings.NewReader(in.Body)
		}
		req, err := http.NewRequestWithContext(reqCtx, method, parsedURL.String(), bodyReader)
		if err != nil {
			clearWrite = true
			return nil, agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid http.fetch request"))
		}
		for k, v := range in.Headers {
			req.Header.Set(k, v)
		}

		client := &http.Client{
			Transport: s.fetchTransport(),
			CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
				if len(via) > maxHTTPFetchRedirects {
					return errHTTPTooManyRedirects
				}
				if (nextReq.URL.Scheme != "http" && nextReq.URL.Scheme != "https") || nextReq.URL.Host == "" || nextReq.URL.User != nil {
					return errHTTPRedirectInvalid
				}
				stripCrossHostRedirectCredentials(nextReq, via)
				return nil
			},
		}

		recordAndMarshal := func(res httpFetchResult, respBytes int64, respSHA string) (jsontext.Value, error) {
			durationMs := max(clock().Sub(start).Milliseconds(), 0)
			scrubbedURL := scrubPluginSecrets(parsedURL.String(), secrets)
			errCode, errMsg := "", ""
			if res.Error != nil {
				errCode = res.Error.Code
				errMsg = scrubPluginSecrets(res.Error.Message, secrets)
			}
			rec := model.PluginHTTPRecord{
				Timestamp:      start.UTC(),
				Method:         method,
				URL:            scrubbedURL,
				Status:         res.Status,
				OK:             res.OK,
				DurationMs:     durationMs,
				ResponseBytes:  respBytes,
				ResponseSHA256: respSHA,
				ErrorCode:      errCode,
				ErrorMessage:   errMsg,
			}
			s.recordHTTPRecord(pkg, rec)
			if rawAudit, aErr := json.Marshal(struct {
				Method         string `json:"method"`
				URL            string `json:"url"`
				Status         int    `json:"status"`
				OK             bool   `json:"ok"`
				DurationMs     int64  `json:"durationMs"`
				ResponseBytes  int64  `json:"responseBytes"`
				ResponseSHA256 string `json:"responseSha256,omitempty"`
				ErrorCode      string `json:"errorCode,omitempty"`
				ErrorMessage   string `json:"errorMessage,omitempty"`
			}{
				Method:         rec.Method,
				URL:            rec.URL,
				Status:         rec.Status,
				OK:             rec.OK,
				DurationMs:     rec.DurationMs,
				ResponseBytes:  rec.ResponseBytes,
				ResponseSHA256: rec.ResponseSHA256,
				ErrorCode:      rec.ErrorCode,
				ErrorMessage:   rec.ErrorMessage,
			}, json.Deterministic(true)); aErr == nil {
				auditSummary = string(rawAudit)
			}
			return json.Marshal(res)
		}

		resp, doErr := client.Do(req)
		if doErr != nil {
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			clearWrite = true
			code, msg := classifyHTTPFetchError(doErr)
			return recordAndMarshal(httpFetchResult{
				OK:      false,
				Status:  0,
				Headers: map[string]string{},
				Body:    "",
				Error:   &httpFetchError{Code: code, Message: msg},
			}, 0, "")
		}
		defer resp.Body.Close()

		respHeaders := make(map[string]string, len(resp.Header))
		for k, vals := range resp.Header {
			respHeaders[strings.ToLower(k)] = strings.Join(vals, ", ")
		}

		bodyData, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPFetchResponseBytes+1))
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			clearWrite = true
			code, msg := classifyHTTPFetchError(readErr)
			return recordAndMarshal(httpFetchResult{
				OK:      false,
				Status:  0,
				Headers: map[string]string{},
				Body:    "",
				Error:   &httpFetchError{Code: code, Message: msg},
			}, 0, "")
		}

		if len(bodyData) > maxHTTPFetchResponseBytes {
			return recordAndMarshal(httpFetchResult{
				OK:      false,
				Status:  resp.StatusCode,
				Headers: respHeaders,
				Body:    "",
				Error: &httpFetchError{
					Code:    "response_too_large",
					Message: fmt.Sprintf("HTTP response body exceeds %d byte limit", maxHTTPFetchResponseBytes),
				},
			}, int64(len(bodyData)), "")
		}

		sum := sha256.Sum256(bodyData)
		shaHex := hex.EncodeToString(sum[:])
		okStatus := resp.StatusCode >= 200 && resp.StatusCode < 300
		return recordAndMarshal(httpFetchResult{
			OK:      okStatus,
			Status:  resp.StatusCode,
			Headers: respHeaders,
			Body:    string(bodyData),
		}, int64(len(bodyData)), shaHex)
	}

	return op, nil
}
