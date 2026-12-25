package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/internal/morningcli/cli"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

var channelScaffoldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

type channelCreateOptions struct {
	Name      string
	Lang      string
	Transport string
	Tier      string
	Out       string
	Force     bool
	WithUI    bool
}

type channelCreateResult struct {
	Name      string   `json:"name"`
	Lang      string   `json:"lang"`
	Transport string   `json:"transport"`
	Tier      string   `json:"tier"`
	Dir       string   `json:"dir"`
	Files     []string `json:"files"`
	WithUI    bool     `json:"withUI,omitempty"`
}

func runChannelDX(parent *cobra.Command, args []string, started *bool) error {
	root := &cobra.Command{
		Use:               "morning channel",
		Short:             "Scaffold or verify Channels",
		SilenceUsage:      true,
		SilenceErrors:     true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.SetOut(parent.OutOrStdout())
	root.SetErr(parent.ErrOrStderr())
	root.SetIn(parent.InOrStdin())
	root.SetFlagErrorFunc(func(*cobra.Command, error) error { return usageError() })
	root.AddCommand(channelCreateCommand(started), channelCheckCommand(started))
	root.SetArgs(args)
	subCmd, err := root.ExecuteContextC(parent.Context())
	if err != nil {
		if _, ok := stderrors.AsType[cliFailure](err); ok {
			return err
		}
		if subCmd != nil && (subCmd.Flags().Lookup("json") != nil || subCmd.InheritedFlags().Lookup("json") != nil) {
			machine, _ := subCmd.Flags().GetBool("json")
			if !*started {
				machine = route.JSONRequested(args)
			}
			if machine {
				code := 1
				if !*started {
					code, err = 2, usageError()
				}
				cli.WriteFailure(parent.OutOrStdout(), err)
				return cliFailure{err: err, code: code}
			}
		}
	}
	return err
}

func channelCreateCommand(started *bool) *cobra.Command {
	var opts channelCreateOptions
	cmd := &cobra.Command{
		Use:   "create NAME",
		Short: "Scaffold a new morning Channel project offline",
		Long:  "Scaffold a runnable Channel project in Go, TypeScript, or Python using yamux, morning.jsonrpc.v1 WebSocket, or stdio JSON-RPC 2.0.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			*started = true
			opts.Name = args[0]
			result, err := createChannelScaffold(opts)
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(result, jsontext.WithIndent("  "))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
			return err
		},
	}
	cmd.Flags().StringVar(&opts.Lang, "lang", "", "Target language: go, ts, or python (defaults to go for yamux, otherwise python)")
	cmd.Flags().StringVar(&opts.Transport, "transport", "", "Channel transport: yamux, ws, or stdio (defaults to yamux for go, otherwise stdio)")
	cmd.Flags().StringVar(&opts.Tier, "tier", "t2", "Conformance tier: t0 (send-only), t2 (source-authoritative read + events), or t3 (full directory sync)")
	cmd.Flags().StringVar(&opts.Out, "out", "", "Output directory (defaults to ./<name>)")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Allow writing into a non-empty directory")
	cmd.Flags().BoolVar(&opts.WithUI, "with-ui", false, "Generate a zero-build morning-kit ui/index.html view wired to the ui://manifest resource and file reads")
	return cmd
}

func createChannelScaffold(opts channelCreateOptions) (channelCreateResult, error) {
	name := strings.TrimSpace(opts.Name)
	if !channelScaffoldNameRe.MatchString(name) || name == "morning" {
		return channelCreateResult{}, errors.ErrInvalidArgument.New("Channel name must match ^[a-z][a-z0-9_-]{0,63}$ and cannot be 'morning'.")
	}
	lang := strings.ToLower(strings.TrimSpace(opts.Lang))
	transport := strings.ToLower(strings.TrimSpace(opts.Transport))
	if lang == "" {
		if transport == "yamux" {
			lang = "go"
		} else {
			lang = "python"
		}
	}
	if transport == "" {
		if lang == "go" {
			transport = "yamux"
		} else {
			transport = "stdio"
		}
	}
	switch lang {
	case "go", "ts", "python":
	default:
		return channelCreateResult{}, errors.ErrInvalidArgument.New("Unsupported --lang; use go, ts, or python.")
	}
	switch transport {
	case "yamux", "ws", "stdio":
	default:
		return channelCreateResult{}, errors.ErrInvalidArgument.New("Unsupported --transport; use yamux, ws, or stdio.")
	}
	if transport == "yamux" && lang != "go" {
		return channelCreateResult{}, errors.ErrInvalidArgument.New("Transport yamux is only supported for --lang go; use --transport stdio or --transport ws for Python and TypeScript.")
	}
	tier := strings.ToLower(strings.TrimSpace(opts.Tier))
	if tier == "" {
		tier = "t2"
	}
	switch tier {
	case "t0", "t2", "t3":
	case "t1":
		return channelCreateResult{}, errors.ErrInvalidArgument.New("Tier T1 (push-only) is not supported; use t0 (send-only), t2 (source-authoritative read), or t3 (full directory sync).")
	default:
		return channelCreateResult{}, errors.ErrInvalidArgument.New("Unsupported --tier; use t0, t2, or t3.")
	}

	targetDir := opts.Out
	if targetDir == "" {
		targetDir = name
	}
	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		return channelCreateResult{}, err
	}
	if entries, err := os.ReadDir(absDir); err == nil && len(entries) > 0 && !opts.Force {
		return channelCreateResult{}, errors.ErrConflict.New("Target directory is not empty; pass --force to overwrite.")
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return channelCreateResult{}, err
	}

	files := buildChannelScaffoldFiles(name, lang, transport, tier, opts.WithUI)
	written := make([]string, 0, len(files))
	for rel, content := range files {
		full := filepath.Join(absDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return channelCreateResult{}, err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".py") {
			mode = 0o755
		}
		if err := os.WriteFile(full, []byte(content), mode); err != nil {
			return channelCreateResult{}, err
		}
		written = append(written, rel)
	}
	slices.Sort(written)
	return channelCreateResult{
		Name:      name,
		Lang:      lang,
		Transport: transport,
		Tier:      tier,
		Dir:       absDir,
		Files:     written,
		WithUI:    opts.WithUI,
	}, nil
}

func buildChannelScaffoldFiles(name, lang, transport, tier string, withUI bool) map[string]string {
	var files map[string]string
	switch lang {
	case "python":
		if transport == "stdio" {
			files = map[string]string{
				"channel.py": renderPythonStdioScaffold(name, tier),
				"README.md":  renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		} else {
			files = map[string]string{
				"channel.py": renderPythonWSScaffold(name, tier),
				"README.md":  renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		}
	case "ts":
		if transport == "stdio" {
			files = map[string]string{
				"channel.ts":   renderTypeScriptStdioScaffold(name, tier),
				"package.json": renderTypeScriptPackageJSON(name, transport),
				"README.md":    renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		} else {
			files = map[string]string{
				"channel.ts":   renderTypeScriptWSScaffold(name, tier),
				"package.json": renderTypeScriptPackageJSON(name, transport),
				"README.md":    renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		}
	default:
		switch transport {
		case "yamux":
			files = map[string]string{
				"main.go":   renderGoYamuxScaffold(name, tier),
				"go.mod":    renderGoYamuxMod(name),
				"README.md": renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		case "ws":
			files = map[string]string{
				"main.go":   renderGoWSScaffold(name, tier),
				"go.mod":    renderGoWSMod(name),
				"README.md": renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		default:
			files = map[string]string{
				"main.go":   renderGoStdioScaffold(name, tier),
				"go.mod":    fmt.Sprintf("module %s\n\ngo 1.27\n", name),
				"README.md": renderChannelScaffoldReadme(name, lang, transport, tier),
			}
		}
	}
	if !withUI {
		return files
	}
	uiFileID := id.NewTypeID("file")
	files["ui/index.html"] = renderChannelScaffoldUI(name)
	switch lang {
	case "python":
		files["channel.py"] = injectUIIntoPythonScaffold(files["channel.py"], uiFileID)
	case "ts":
		files["channel.ts"] = injectUIIntoTypeScriptScaffold(files["channel.ts"], uiFileID)
	default:
		if transport == "yamux" {
			files["main.go"] = injectUIIntoGoYamuxScaffold(files["main.go"], uiFileID)
		} else {
			files["main.go"] = injectUIIntoGoJSONRPCScaffold(files["main.go"], uiFileID)
		}
	}
	return files
}

func renderChannelScaffoldReadme(name, lang, transport, tier string) string {
	var runCmd string
	switch lang {
	case "python":
		runCmd = "python3 channel.py"
	case "ts":
		runCmd = "node channel.ts"
	default:
		runCmd = "go run ."
	}
	return fmt.Sprintf(`# %s

Generated morning Channel scaffold (%s / %s / %s).

## Quick check

`+"```sh"+`
morning channel check --transport %s --tier %s -- %s
`+"```"+`
`, name, lang, transport, strings.ToUpper(tier), transport, tier, runCmd)
}
