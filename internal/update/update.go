// Package update verifies release binaries and replaces the resolved executable in place.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

// PublicKey and ReleaseURL are embedded by the release builder, never loaded from runtime configuration.
var PublicKey string
var ReleaseURL = "https://api.github.com/repos/vibeidle/morning/releases/latest"

// Target names the resolved installation; Bundle is empty for a bare binary.
type Target struct{ Executable, Bundle string }

// Current resolves the executable before choosing the installation type.
func Current() (Target, error) {
	exe, err := os.Executable()
	if err != nil {
		return Target{}, err
	}
	return Resolve(version.Current(), exe, runtime.GOOS, runtime.GOARCH, inContainer())
}

// Resolve rejects unsupported installations before any release download.
func Resolve(current, exe, goos, goarch string, container bool) (Target, error) {
	if _, ok := releaseVersion(current); !ok {
		return Target{}, errors.ErrInvalidArgument.New("This build came from source; update it the way you built it.")
	}
	if container {
		return Target{}, errors.ErrUnavailable.New("morning runs in a container; pull the new image and recreate the container.")
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		if goos != "windows" {
			return Target{}, err
		}
		real, err = filepath.Abs(exe)
		if err != nil {
			return Target{}, err
		}
	}
	if cmd, managed := ManagedMarker(real); managed {
		if cmd != "" {
			return Target{}, errors.ErrUnavailable.New(fmt.Sprintf("This installation is managed externally; update it with: %s", cmd))
		}
		return Target{}, errors.ErrUnavailable.New("This installation is managed externally; update it through the package manager that installed it.")
	}
	target := Target{Executable: real}
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(real)))
	if goos == "darwin" && filepath.Ext(bundle) == ".app" && filepath.Base(filepath.Dir(real)) == "MacOS" && filepath.Base(filepath.Dir(filepath.Dir(real))) == "Contents" {
		target.Bundle = bundle
	}
	switch goos {
	case "darwin":
		if goarch != "arm64" {
			return Target{}, errors.ErrUnavailable.New("Official macOS updates are published for Apple Silicon (arm64) only.")
		}
		if target.Bundle == "" {
			return Target{}, errors.ErrUnavailable.New("Self-update on macOS requires the morning.app bundle; install morning.app or update from source.")
		}
	case "windows":
		if goarch != "amd64" {
			return Target{}, errors.ErrUnavailable.New("Official Windows updates are published for 64-bit Windows (amd64) only.")
		}
	default:
		return Target{}, errors.ErrUnavailable.New("Official Linux releases are distributed as Docker images; update your container or rebuild from source.")
	}
	path := real
	if target.Bundle != "" {
		path = target.Bundle
	}
	probe, err := os.CreateTemp(filepath.Dir(path), ".morning-write-*")
	if err != nil {
		return Target{}, errors.ErrUnavailable.New(fmt.Sprintf("Cannot update %s: %v", path, err))
	}
	name := probe.Name()
	if err := probe.Close(); err != nil {
		os.Remove(name)
		return Target{}, err
	}
	if err := os.Remove(name); err != nil {
		return Target{}, err
	}
	return target, nil
}

func inContainer() bool {
	for _, path := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	if os.Getenv("container") != "" {
		return true
	}
	b, _ := os.ReadFile("/proc/1/cgroup")
	return strings.Contains(string(b), "docker") || strings.Contains(string(b), "kubepods") || strings.Contains(string(b), "containerd")
}

func releaseVersion(s string) ([3]uint64, bool) {
	var result [3]uint64
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return result, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 1 && p[0] == '0' {
			return result, false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return result, false
			}
		}
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return result, false
		}
		result[i] = n
	}
	return result, true
}

// Newer compares the stable release versions published by Morning.
func Newer(candidate, current string) bool {
	a, ok := releaseVersion(candidate)
	if !ok {
		return false
	}
	b, ok := releaseVersion(current)
	if !ok {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// Client checks and downloads bare binaries. HTTP and the release URL can be supplied for an isolated source.
type Client struct {
	HTTP                        *http.Client
	URL, Key, Version, OS, Arch string
}

// NewClient uses the release source and public key built into this executable.
func NewClient() *Client {
	return &Client{HTTP: &http.Client{Timeout: 10 * time.Minute}, URL: ReleaseURL, Key: PublicKey, Version: version.Current(), OS: runtime.GOOS, Arch: runtime.GOARCH}
}

// Release holds the assets of one immutable version, rather than mixing latest URLs across requests.
type Release struct {
	Version    string `json:"tag_name"`
	HTMLURL    string `json:"html_url"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

func (c *Client) get(ctx context.Context, raw string) (io.ReadCloser, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return nil, fmt.Errorf("updates require HTTPS: %s", raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	ua := "morning"
	if v := strings.TrimSpace(c.Version); v != "" {
		ua += "/" + v
	}
	req.Header.Set("User-Agent", ua)
	if strings.EqualFold(u.Hostname(), "api.github.com") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	client := *c.HTTP
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many update redirects")
		}
		if req.URL.Scheme != "https" && req.URL.Host != u.Host {
			return fmt.Errorf("unsafe update redirect")
		}
		if u.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("update redirect requires HTTPS")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0") {
			return nil, fmt.Errorf("update download: rate limit exceeded (HTTP %d); try again later", resp.StatusCode)
		}
		return nil, fmt.Errorf("update download: HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

// Check reports a strictly newer stable release without downloading its payload.
func (c *Client) Check(ctx context.Context) (*Release, error) {
	body, err := c.get(ctx, c.URL)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var r Release
	if err := json.UnmarshalRead(io.LimitReader(body, 1<<20), &r); err != nil {
		return nil, err
	}
	if _, ok := releaseVersion(r.Version); !ok {
		return nil, fmt.Errorf("invalid release version")
	}
	if r.Draft || r.Prerelease || !Newer(r.Version, c.Version) {
		return nil, nil
	}
	return &r, nil
}

func (r *Release) asset(name string) (string, int64, error) {
	var found string
	var size int64
	for _, a := range r.Assets {
		if a.Name == name {
			if found != "" {
				return "", 0, fmt.Errorf("duplicate release asset %s", name)
			}
			found = a.URL
			size = a.Size
		}
	}
	if found == "" {
		return "", 0, fmt.Errorf("release %s has no %s", r.Version, name)
	}
	return found, size, nil
}

func (c *Client) small(ctx context.Context, r *Release, name string, limit int64) ([]byte, error) {
	raw, _, err := r.asset(name)
	if err != nil {
		return nil, err
	}
	body, err := c.get(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is too large", name)
	}
	return b, nil
}

// AppIdentifier is the bundle identifier signed into mygo update manifests.
const AppIdentifier = "com.vibeidle.morning"

// MygoFile identifies an update file in mygo's canonical signature2 statement.
type MygoFile struct {
	App     string
	Kind    string
	Target  string
	Version string
	From    string
}

// MygoStatement builds the exact mygo-update-file-2 payload signed by signature2.
func MygoStatement(file MygoFile, payload []byte) []byte {
	digest := sha256.Sum256(payload)
	return fmt.Appendf(nil, "mygo-update-file-2\napp %s\nkind %s\ntarget %s\nversion %s\nfrom %s\nsha256 %x\n", file.App, file.Kind, file.Target, file.Version, file.From, digest[:])
}

// SignMygoFile signs the canonical mygo-update-file-2 statement with key and returns base64.
func SignMygoFile(key ed25519.PrivateKey, file MygoFile, payload []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, MygoStatement(file, payload)))
}

// VerifyMygoFile checks the base64 Ed25519 signature2 over a file's mygo-update-file-2 statement.
func VerifyMygoFile(key string, file MygoFile, payload []byte, signature string) error {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid update public key")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signature))
	if err != nil {
		return fmt.Errorf("invalid update signature2")
	}
	if !ed25519.Verify(pub, MygoStatement(file, payload), sig) {
		return fmt.Errorf("update signature2 verification failed")
	}
	return nil
}

// Verify checks the base64 Ed25519 signature over a SHA-256 digest, as mygo does.
func Verify(key string, payload []byte, signature string) error {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid update public key")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signature))
	if err != nil {
		return fmt.Errorf("invalid update signature")
	}
	digest := sha256.Sum256(payload)
	if !ed25519.Verify(pub, digest[:], sig) {
		return fmt.Errorf("update signature verification failed")
	}
	return nil
}

// Install verifies the signed checksum list and payload before an atomic same-directory rename.
// The signed list must name the selected version to prevent replay of an older release.
func (c *Client) Install(ctx context.Context, r *Release, target Target) error {
	if !Newer(r.Version, c.Version) {
		return fmt.Errorf("refusing an update that is not newer")
	}
	sums, err := c.small(ctx, r, "SHA256SUMS", 1<<20)
	if err != nil {
		return err
	}
	signature, err := c.small(ctx, r, "SHA256SUMS.sig", 1024)
	if err != nil {
		return err
	}
	if err := Verify(c.Key, sums, string(signature)); err != nil {
		return err
	}
	if !strings.HasPrefix(string(sums), "# morning "+r.Version+"\n") {
		return fmt.Errorf("signed SHA256SUMS version mismatch")
	}
	name := AssetName(c.OS, c.Arch)
	var digest string
	for line := range strings.SplitSeq(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			if digest != "" {
				return fmt.Errorf("duplicate checksum for %s", name)
			}
			digest = fields[0]
		}
	}
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size {
		return fmt.Errorf("missing or invalid checksum for %s", name)
	}
	raw, size, err := r.asset(name)
	if err != nil {
		return err
	}
	if size <= 0 || size > 1<<30 {
		return fmt.Errorf("invalid binary size %d", size)
	}
	file, err := os.CreateTemp(filepath.Dir(target.Executable), ".morning-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	body, err := c.get(ctx, raw)
	if err != nil {
		return err
	}
	defer body.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(body, size+1))
	if err != nil {
		return fmt.Errorf("downloading binary: %w", err)
	}
	if n != size {
		return fmt.Errorf("truncated or oversized binary: got %d bytes, want %d", n, size)
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("binary checksum verification failed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(target.Executable)
	if err != nil {
		return err
	}
	if err := file.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := ReplaceFile(file.Name(), target.Executable); err != nil {
		return fmt.Errorf("replace %s: %w", target.Executable, err)
	}
	if c.OS == "windows" {
		updateInstalledDisplayVersion(target.Executable, r.Version)
	}
	return nil
}

type settleEnvState struct {
	ci            string
	noInstall     string
	sshConnection string
	sshTTY        string
}

func readSettleEnv() settleEnvState {
	return settleEnvState{
		ci:            os.Getenv("CI"),
		noInstall:     os.Getenv("MORNING_NO_INSTALL"),
		sshConnection: os.Getenv("SSH_CONNECTION"),
		sshTTY:        os.Getenv("SSH_TTY"),
	}
}

// Settle handles double-click self-installation when a freshly downloaded Windows binary is launched interactively.
func Settle(ctx context.Context, args []string) (bool, error) {
	return settlePlatform(ctx, args, readSettleEnv())
}
