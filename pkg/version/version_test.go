package version

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersionPriority(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ linked, module, want string }{
		{"v1.2.3", "v0.9.0", "v1.2.3"},
		{"v1.2.3", "(devel)", "v1.2.3"},
		{"(dev)", "v1.0.0", "v1.0.0"},
		{"(dev)", "(devel)", "(devel)"},
		{"(dev)", "", "(dev)"},
	} {
		if got := resolveVersion(tt.linked, tt.module); got != tt.want {
			t.Fatalf("%+v: %s", tt, got)
		}
	}
}

func TestBuildInfoFormatting(t *testing.T) {
	t.Parallel()
	summary := fmt.Sprintf("version v1.2.3 %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	for _, mod := range []bool{false, true} {
		if got := formatMore(mod, "v1.2.3", debug.BuildInfo{}); got != summary {
			t.Fatalf("summary: %q", got)
		}
	}
	bi := debug.BuildInfo{GoVersion: "go1.27.1", Path: "example.test/app", Main: debug.Module{Path: "example.test/app", Version: "v1.0.0"}, Deps: []*debug.Module{{Path: "example.test/lib", Version: "v0.1.0"}}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef"}}}
	got := formatMore(true, "v1.2.3", bi)
	want := "\tgo\tgo1.27.1\n" +
		"\tpath\texample.test/app\n" +
		"\tmod\texample.test/app\tv1.0.0\t\n" +
		"\tdep\texample.test/lib\tv0.1.0\t\n" +
		"\tbuild\tvcs.revision=abcdef\n"
	if got != want {
		t.Fatalf("details: %q", got)
	}
	if got := GetMore(false); !strings.HasPrefix(got, "version "+Current()+" ") {
		t.Fatal(got)
	}
	if got := GetMore(true); !strings.HasSuffix(got, "\n") {
		t.Fatal(got)
	}
}

func TestLinkerVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dir := t.TempDir()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	rootMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	goLine := ""
	for line := range strings.SplitSeq(string(rootMod), "\n") {
		if strings.HasPrefix(line, "go ") {
			goLine = strings.TrimSpace(line)
			break
		}
	}
	if goLine == "" {
		t.Fatal("root go.mod has no go directive")
	}
	mod := fmt.Sprintf("module example.test/versioncheck\n\n%s\n\nrequire github.com/vibeidle/morning v0.0.0\nreplace github.com/vibeidle/morning => %q\n", goLine, root)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "main.go")
	if err := os.WriteFile(source, []byte(`package main
import("fmt"; "runtime/debug"; "github.com/vibeidle/morning/pkg/version")
func main(){bi,ok:=debug.ReadBuildInfo();if !ok || bi.Main.Version=="" {panic("missing main module version")};fmt.Println(bi.Main.Version);fmt.Println(version.Current());fmt.Print(version.GetMore(false))}
`), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "app")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	for _, linked := range []string{"", "v1.2.3"} {
		args := []string{"build", "-o", binary}
		if linked != "" {
			args = append(args, "-ldflags=-X github.com/vibeidle/morning/pkg/version.Version="+linked)
		}
		cmd := exec.CommandContext(t.Context(), "go", append(args, ".")...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
		out, err := exec.CommandContext(t.Context(), binary).CombinedOutput()
		module, result, _ := strings.Cut(string(out), "\n")
		want := cmp.Or(linked, module)
		if err != nil || !strings.HasPrefix(result, want+"\nversion "+want+" ") {
			t.Fatalf("linked=%q, want version %q: %v\n%s", linked, want, err, out)
		}
	}
}
