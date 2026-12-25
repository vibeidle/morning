package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func extractDatabases(input io.Reader, dest string, names ...string) error {
	r := tar.NewReader(input)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Base(h.Name)
		if !slices.Contains(names, name) {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("preflight database is not a regular file: %s", name)
		}
		f, err := os.OpenFile(filepath.Join(dest, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, r)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return err
		}
	}
}

// copyDatabase tolerates a missing optional WAL or SHM file only when Docker returns its archive file-not-found diagnostic.
func copyDatabase(ctx context.Context, cid, src, dest string, optional bool) error {
	cmd := exec.CommandContext(ctx, "docker", "cp", cid+":"+src, "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	extractErr := extractDatabases(pipe, filepath.Dir(dest), filepath.Base(src))
	pipe.Close()
	cmdErr := cmd.Wait()
	if optional && cmdErr != nil && strings.Contains(stderr.String(), "Could not find the file "+src+" in container ") {
		return nil
	}
	if err := errors.Join(extractErr, cmdErr); err != nil {
		return fmt.Errorf("copy database %s: %w", src, err)
	}
	if _, err := os.Stat(dest); err != nil {
		return fmt.Errorf("database archive omitted %s", src)
	}
	return nil
}

func (o *operation) liveQuiet(ctx context.Context) (err error) {
	if o.cfg.Backend == "postgres" {
		s, err := postgresSnapshot(ctx, os.Getenv(o.cfg.PostgresEnv))
		if err != nil {
			return err
		}
		return s.quiet()
	}
	paths := []string{o.cfg.SQLitePath, "db/workflow.db"}
	if o.cfg.Mode == "binary" {
		return sqliteIdle(ctx, o.cfg.Home, paths)
	}
	tmp := filepath.Join(o.dir, "preflight-"+rand.Text())
	err = os.Mkdir(tmp, 0755)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	id, err := command(ctx, o.compose("ps", "-q", o.cfg.Service)...)
	if err != nil {
		return err
	}
	cid := strings.TrimSpace(string(id))
	if cid == "" {
		return errors.New("no running container for database preflight")
	}
	started := time.Now()
	if _, err := command(ctx, "docker", "pause", cid); err != nil {
		return err
	}
	paused := true
	resume := func() error {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, resumeErr := command(cleanup, "docker", "unpause", cid)
		if resumeErr != nil {
			return fmt.Errorf("unpause failed; run docker unpause %s: %w", cid, resumeErr)
		}
		paused = false
		fmt.Printf("preflight container pause duration: %s\n", time.Since(started).Round(time.Millisecond))
		return nil
	}
	defer func() {
		if paused {
			err = errors.Join(err, resume())
		}
	}()
	seen := map[string]bool{}
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tmp, path)), 0755); err != nil {
			return err
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			src := filepath.ToSlash(filepath.Join(o.cfg.Home, path)) + suffix
			if err := copyDatabase(ctx, cid, src, filepath.Join(tmp, path)+suffix, suffix != ""); err != nil {
				return err
			}
		}
	}
	if err := resume(); err != nil {
		return err
	}
	return sqliteIdle(ctx, tmp, paths)
}
