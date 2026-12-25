// Package main implements upgrade, performing an explicitly configured, single-instance maintenance operation.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vibeidle/morning/internal/update"
)

type config struct {
	Mode           string   `json:"mode"`
	State          string   `json:"state"`
	Home           string   `json:"home"`
	Binary         string   `json:"binary"`
	Stop           []string `json:"stop"`
	Start          []string `json:"start"`
	ComposeFiles   []string `json:"composeFiles"`
	Project        string   `json:"project"`
	Service        string   `json:"service"`
	Backend        string   `json:"backend"`
	SQLitePath     string   `json:"sqlitePath"`
	PostgresEnv    string   `json:"postgresEnv"`
	RestoreEnv     string   `json:"restoreEnv"`
	URL            string   `json:"url"`
	AdminKeyEnv    string   `json:"adminKeyEnv"`
	CLI            []string `json:"cli"`
	CLIAgent       string   `json:"cliAgent"`
	CLIChannelID   string   `json:"cliChannelID"`
	CLISessionID   string   `json:"cliSessionID"`
	CLIMessageID   string   `json:"cliMessageID"`
	MessageContent string   `json:"messageContent"`
	TestChannelID  string   `json:"testChannelID"`
	TestSessionID  string   `json:"testSessionID"`
	TimeoutSeconds int      `json:"timeoutSeconds"`
	MinFreeBytes   uint64   `json:"minFreeBytes"`
}

type record struct {
	ConfigHash     string   `json:"configHash"`
	OldVersion     string   `json:"oldVersion"`
	NewVersion     string   `json:"newVersion"`
	OldImage       string   `json:"oldImage,omitempty"`
	NewImage       string   `json:"newImage,omitempty"`
	OldBinaryHash  string   `json:"oldBinaryHash,omitempty"`
	Phase          string   `json:"phase"`
	Before         snapshot `json:"before"`
	After          snapshot `json:"after"`
	RollbackBefore snapshot `json:"rollbackBefore"`
	RollbackAfter  snapshot `json:"rollbackAfter"`
}

type operation struct {
	cfg                     config
	configPath, dir, target string
	localArtifacts, image   string
	goos, goarch            string
	rec                     record
	api                     *apiClient
}

func (o *operation) platform() (string, string) {
	goos, goarch := o.goos, o.goarch
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos, goarch
}

// command omits arguments and stderr from failure messages because either can contain deployment credentials.
func command(ctx context.Context, argv ...string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("missing command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w (stderr withheld; check the service log)", filepath.Base(argv[0]), err)
	}
	return out, nil
}

func writeJSON(path string, value any) error {
	b, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", append(b, '\n'), 0644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v, json.RejectUnknownMembers(true))
}

func (c *config) validate() error {
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 120
	}
	if c.MinFreeBytes == 0 {
		c.MinFreeBytes = 1 << 30
	}
	if c.SQLitePath == "" {
		c.SQLitePath = "db/morning.db"
	}
	if c.Service == "" {
		c.Service = "morning"
	}
	if !filepath.IsAbs(c.State) || c.State == "/" || !filepath.IsAbs(c.Home) || c.Home == "/" || c.TimeoutSeconds < 1 {
		return errors.New("state and home must be explicit absolute paths, home must not be /, timeout must be positive")
	}
	if c.Backend != "sqlite" && c.Backend != "postgres" {
		return errors.New("backend must be sqlite or postgres")
	}
	if !filepath.IsLocal(c.SQLitePath) {
		return errors.New("sqlitePath must be inside home; external databases cannot be omitted from backup")
	}
	if c.Backend == "postgres" && (os.Getenv(c.PostgresEnv) == "" || os.Getenv(c.RestoreEnv) == "") {
		return errors.New("PostgreSQL requires production and isolated restore DSN environment variables")
	}
	if c.Mode == "binary" {
		if !filepath.IsAbs(c.Binary) || len(c.Start) == 0 || len(c.Stop) == 0 {
			return errors.New("binary mode requires absolute binary path and explicit start/stop argv")
		}
		if rel, err := filepath.Rel(c.Home, c.State); err != nil || rel == "." || filepath.IsLocal(rel) {
			return errors.New("state must be outside home (backups must not include themselves)")
		}
	} else if c.Mode == "compose" {
		if len(c.ComposeFiles) == 0 || !regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`).MatchString(c.Project) {
			return errors.New("compose mode requires explicit files and project")
		}
		for _, p := range c.ComposeFiles {
			if !filepath.IsAbs(p) {
				return errors.New("compose files must be absolute")
			}
		}
	} else {
		return errors.New("mode must be binary or compose")
	}
	if c.URL == "" || c.AdminKeyEnv == "" || len(c.CLI) == 0 || c.CLIChannelID == "" || c.CLISessionID == "" || c.CLIMessageID == "" || c.MessageContent == "" || c.TestChannelID == "" || c.TestSessionID == "" {
		return errors.New("login, known CLI message, CLI command and explicit test-only Channel are required")
	}
	return nil
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if err := errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
		return errors.Join(err, os.Remove(dst))
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup refuses non-regular data file: %s", rel)
		}
		return copyFile(path, to, 0644)
	})
}

func version(out []byte) (string, error) {
	f := strings.Fields(string(out))
	if len(f) < 4 || f[0] != "morning" || f[1] != "version" {
		return "", errors.New("unrecognized morning version output")
	}
	return f[2], nil
}

func checksum(binary, sums, name string) error {
	raw, err := os.ReadFile(sums)
	if err != nil {
		return err
	}
	var want string
	for line := range strings.SplitSeq(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			if want != "" {
				return errors.New("duplicate checksum entry")
			}
			want = f[0]
		}
	}
	f, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if want != hex.EncodeToString(h.Sum(nil)) {
		return errors.New("release SHA256 checksum missing or mismatched")
	}
	return nil
}

func (o *operation) compose(args ...string) []string {
	a := []string{"docker", "compose", "-p", o.cfg.Project}
	for _, p := range o.cfg.ComposeFiles {
		a = append(a, "-f", p)
	}
	if _, err := os.Stat(filepath.Join(o.cfg.State, "image.json")); err == nil {
		a = append(a, "-f", filepath.Join(o.cfg.State, "image.json"))
	}
	return append(a, args...)
}

func (o *operation) runningVersion(ctx context.Context) (string, error) {
	argv := []string{o.cfg.Binary, "version"}
	if o.cfg.Mode == "compose" {
		argv = o.compose("exec", "-T", o.cfg.Service, "morning", "version")
	}
	b, err := command(ctx, argv...)
	if err != nil {
		return "", err
	}
	return version(b)
}

func (o *operation) lifecycle(ctx context.Context, start bool) error {
	argv := o.cfg.Stop
	if start {
		argv = o.cfg.Start
	}
	if o.cfg.Mode == "compose" {
		argv = o.compose("stop", o.cfg.Service)
		if start {
			argv = o.compose("up", "-d", "--no-deps", "--pull", "never", o.cfg.Service)
		}
	}
	_, err := command(ctx, argv...)
	if err != nil {
		return err
	}
	if start {
		return o.api.waitHealth(ctx)
	}
	if o.cfg.Mode == "compose" {
		b, err := command(ctx, o.compose("ps", "--status", "running", "-q", o.cfg.Service)...)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(b)) != "" {
			return errors.New("compose service is still running")
		}
	}
	if err := o.api.health(ctx); err == nil {
		return errors.New("stop command left the HTTP service running; backup refused")
	}
	return nil
}

// capture requires a stopped service so the copied home includes consistent SQLite WAL files, including those on named Docker volumes.
func (o *operation) capture(ctx context.Context, name string) (string, error) {
	dest := filepath.Join(o.dir, name)
	if o.cfg.Mode == "binary" {
		return dest, copyTree(o.cfg.Home, dest)
	}
	if err := os.Mkdir(dest, 0755); err != nil {
		return "", err
	}
	_, err := command(ctx, o.compose("cp", o.cfg.Service+":"+o.cfg.Home+"/.", dest)...)
	return dest, err
}

func (o *operation) prepare(ctx context.Context) error {
	if err := o.checkDirection(); err != nil {
		return err
	}
	if o.cfg.Mode == "compose" {
		ref := "ghcr.io/vibeidle/morning:" + o.target
		if o.localArtifacts != "" {
			if o.image == "" {
				return errors.New("local drill requires both local-artifacts and local-image")
			}
			ref = o.image
		} else if _, err := command(ctx, "docker", "pull", ref); err != nil {
			return err
		}
		id, err := command(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", ref)
		if err != nil {
			return err
		}
		o.rec.NewImage = strings.TrimSpace(string(id))
		out, err := command(ctx, "docker", "run", "--rm", "--network", "none", "--entrypoint", "morning", o.rec.NewImage, "version")
		if err != nil {
			return err
		}
		v, err := version(out)
		if err != nil || v != o.target {
			return errors.New("target image version does not match requested tag")
		}
		return nil
	}
	goos, goarch := o.platform()
	if o.localArtifacts == "" {
		if err := checkRemoteBinaryPlatform(goos, goarch); err != nil {
			return err
		}
	}
	name := update.AssetName(goos, goarch)
	for _, asset := range []string{name, "SHA256SUMS"} {
		dest := filepath.Join(o.dir, asset)
		if o.localArtifacts != "" {
			if err := copyFile(filepath.Join(o.localArtifacts, asset), dest, 0644); err != nil {
				return err
			}
		} else {
			url := "https://github.com/vibeidle/morning/releases/download/" + o.target + "/" + asset
			if _, err := command(ctx, "curl", "--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--output", dest, url); err != nil {
				return err
			}
		}
	}
	bin := filepath.Join(o.dir, name)
	if err := checksum(bin, filepath.Join(o.dir, "SHA256SUMS"), name); err != nil {
		return err
	}
	if err := os.Chmod(bin, 0755); err != nil {
		return err
	}
	b, err := command(ctx, bin, "version")
	if err != nil {
		return err
	}
	v, err := version(b)
	if err != nil || v != o.target {
		return errors.New("release binary version does not match requested tag")
	}
	return nil
}

func checkRemoteBinaryPlatform(goos, goarch string) error {
	if goos == "windows" && goarch == "amd64" {
		return nil
	}
	switch goos {
	case "darwin":
		if goarch == "arm64" {
			return errors.New("remote bare binary releases are not published for macOS; update morning.app via in-app updates or morning_darwin_arm64.dmg, or pass -local-artifacts for local drills")
		}
		return fmt.Errorf("official macOS releases only support Apple Silicon (darwin/arm64, got darwin/%s); build from source on Intel Macs, or pass -local-artifacts for local drills", goarch)
	case "linux":
		return errors.New("remote bare binary releases are not published for Linux; use mode=compose with ghcr.io/vibeidle/morning, or pass -local-artifacts for local drills")
	default:
		return fmt.Errorf("remote bare binary releases are only published for windows/amd64 (got %s/%s); pass -local-artifacts for local drills", goos, goarch)
	}
}

func (o *operation) install(rollback bool) error {
	if o.cfg.Mode == "compose" {
		image := o.rec.NewImage
		if rollback {
			image = o.rec.OldImage
		}
		return writeJSON(filepath.Join(o.cfg.State, "image.json"), map[string]any{"services": map[string]any{o.cfg.Service: map[string]string{"image": image}}})
	}
	src := filepath.Join(o.dir, update.AssetName(runtime.GOOS, runtime.GOARCH))
	if rollback {
		src = filepath.Join(o.dir, "previous-binary")
	}
	tmp := o.cfg.Binary + ".upgrade-new"
	if err := copyFile(src, tmp, 0755); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := update.ReplaceFile(tmp, o.cfg.Binary); err != nil {
		return err
	}
	ver := o.rec.NewVersion
	if rollback {
		ver = o.rec.OldVersion
	}
	if ver != "" {
		update.SyncInstalledVersion(o.cfg.Binary, ver)
	}
	return nil
}

func main() {
	flags := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	path := flags.String("config", "", "absolute deployment JSON path")
	target := flags.String("tag", "", "exact Release tag")
	local := flags.String("local-artifacts", "", "explicit drill-only Release-layout directory; never used by default")
	image := flags.String("local-image", "", "explicit drill-only locally loaded image")
	receipt := flags.String("record", "", "upgrade record for rollback")
	if err := flags.Parse(os.Args[1:]); err != nil || flags.NArg() != 1 || !slices.Contains([]string{"upgrade", "rollback"}, flags.Arg(0)) {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/upgrade -config /path/config.json [-tag vX.Y.Z | -record /path/record.json] upgrade|rollback")
		os.Exit(2)
	}
	err := execute(*path, *target, *local, *image, *receipt, flags.Arg(0) == "rollback")
	if err != nil {
		fmt.Fprintln(os.Stderr, "upgrade:", err)
		os.Exit(1)
	}
}

func execute(path, target, local, image, receipt string, rollback bool) error {
	o := &operation{configPath: path, target: target, localArtifacts: local, image: image}
	if !filepath.IsAbs(path) {
		return errors.New("config path must be absolute")
	}
	if err := readJSON(path, &o.cfg); err != nil {
		return err
	}
	if err := o.cfg.validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(o.cfg.State, 0755); err != nil {
		return err
	}
	f, err := lock(filepath.Join(o.cfg.State, "upgrade.lock"))
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(o.cfg, json.Deterministic(true))
	if err != nil {
		return err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(b))
	if rollback {
		if err := readJSON(receipt, &o.rec); err != nil {
			return err
		}
		if o.rec.ConfigHash != fingerprint || o.rec.Phase == "rolled-back" {
			return errors.New("record belongs to another configuration or was already rolled back")
		}
		o.dir = filepath.Dir(receipt)
	} else {
		o.dir = filepath.Join(o.cfg.State, "upgrade-"+rand.Text())
		err = os.Mkdir(o.dir, 0755)
		if err != nil {
			return err
		}
		o.rec.ConfigHash = fingerprint
	}
	o.api, err = newAPI(o.cfg)
	if err != nil {
		return err
	}
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithTimeout(signalCtx, time.Duration(o.cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	if rollback {
		return o.rollback(ctx)
	}
	return o.upgrade(ctx)
}
