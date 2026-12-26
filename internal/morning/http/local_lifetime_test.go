package http

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testLocalParentLifetime(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real parent and child processes")
	}
	t.Parallel()
	for _, kill := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "SIGKILL"}[kill], func(t *testing.T) {
			ready, exited, parentReady := make(chan localNotice, 8), make(chan localNotice, 8), make(chan localNotice, 8)
			selfReady, selfExited := make(chan localNotice, 8), make(chan localNotice, 8)
			observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var n localNotice
				if err := json.UnmarshalRead(r.Body, &n); err != nil {
					t.Error(err)
				}
				switch r.URL.Path {
				case "/ready":
					if n.Account == "self" {
						selfReady <- n
					} else {
						ready <- n
					}
				case "/exited":
					if n.Account == "self" {
						selfExited <- n
					} else {
						exited <- n
					}
				case "/parent":
					parentReady <- n
				}
				w.WriteHeader(204)
			}))
			t.Cleanup(observer.Close)
			directory, err := os.MkdirTemp("", "parent-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(directory) })
			socket := filepath.Join(directory, "channel.sock")
			config := localCommand(t, "parent", "parent", observer.URL)
			config.Env = append(config.Env, "MORNING_LOCAL_TEST_SOCKET="+socket)
			launch := func() (*exec.Cmd, func(), <-chan error) {
				t.Helper()
				command := exec.Command(config.Command, config.Args...)
				command.Env = append(os.Environ(), config.Env...)
				command.Stdout, command.Stderr = os.Stdout, os.Stderr
				input, err := command.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := command.Start(); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- command.Wait(); close(done) }()
				stop := func() { input.Close() }
				t.Cleanup(func() {
					stop()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						command.Process.Kill()
						<-done
					}
				})
				return command, stop, done
			}
			receive := func(ch <-chan localNotice) localNotice {
				t.Helper()
				select {
				case n := <-ch:
					return n
				case <-time.After(5 * time.Second):
					t.Fatal("process readiness/exit notification missing")
				}
				return localNotice{}
			}
			parent, stop, done := launch()
			receive(parentReady)
			child := receive(ready)
			childProcess, err := os.FindProcess(child.PID)
			if err != nil {
				t.Fatal(err)
			}
			defer childProcess.Release()
			childGone := false
			defer func() {
				if !childGone {
					childProcess.Kill()
				}
			}()
			startExternal(t, "unix://"+socket, "self", observer.URL)
			self := receive(selfReady)
			if kill {
				if err := parent.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			} else {
				stop()
			}
			select {
			case err := <-done:
				if !kill && err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("parent did not stop")
			}
			if n := receive(exited); n.PID != child.PID {
				t.Fatalf("wrong child exited: %+v", n)
			}
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for childProcess.Signal(syscall.Signal(0)) == nil {
				select {
				case <-deadline.C:
					t.Fatal("supervised child remains after Run returned")
				case <-ticker.C:
				}
			}
			childGone = true
			newParent, _, _ := launch()
			restarted := receive(parentReady)
			newChild := receive(ready)
			if newChild.PID == child.PID {
				t.Fatal("supervised child reconnected instead of exiting")
			}
			select {
			case n := <-selfReady:
				if n.PID != self.PID {
					t.Fatal("self-managed process replaced")
				}
			case n := <-selfExited:
				t.Fatalf("self-managed process exited on disconnect: %+v", n)
			case <-time.After(2 * time.Second):
				t.Fatal("self-managed process did not reconnect")
			}
			raw := localRequest(t, restarted.Endpoint, "GET", "/api/v1/channels", "", http.Header{"Authorization": {"Bearer operator"}}, 200)
			var result struct {
				Data struct {
					Items []struct {
						ID        string `json:"id"`
						AccountID string `json:"accountID"`
						Online    bool   `json:"online"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err)
			}
			owned := 0
			for _, row := range result.Data.Items {
				if row.AccountID == "owned" && row.Online {
					owned++
					if row.ID != newChild.ID {
						t.Fatal("unexpected supervised identity")
					}
				}
			}
			processes, err := exec.Command("ps", "-axo", "pid=,ppid=").Output()
			if err != nil {
				t.Fatal(err)
			}
			childPIDs := []int{}
			for line := range strings.SplitSeq(string(processes), "\n") {
				fields := strings.Fields(line)
				if len(fields) != 2 || fields[1] != strconv.Itoa(newParent.Process.Pid) {
					continue
				}
				pid, err := strconv.Atoi(fields[0])
				if err != nil {
					t.Fatal(err)
				}
				childPIDs = append(childPIDs, pid)
			}
			if len(childPIDs) != 1 || childPIDs[0] != newChild.PID {
				t.Fatalf("restarted parent has child PIDs %v; want only %d", childPIDs, newChild.PID)
			}
			if owned != 1 {
				t.Fatalf("restarted morning has %d online supervised children: %s", owned, raw)
			}
			select {
			case duplicate := <-ready:
				t.Fatalf("duplicate supervised child after restart: %+v", duplicate)
			default:
			}
		})
	}
}
