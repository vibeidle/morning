// Package agentchannel connects the morning-cli local read-only index to the Channel SDK.
// It declares only implemented read-only tools and Files, with no write tools or contact/group/sync.pull.
package agentchannel

import (
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Options holds the local inputs needed to connect one local coding agent collector to morning.
type Options struct {
	// Agent identifies the local coding agent kind: claude, codex, pi, or agy.
	Agent string
	// Home holds derived files. Standalone SDK registration state is saved under HOME/connections;
	// supervised children keep it only in memory.
	Home string
	// Server is the normalized morning origin.
	Server string
	// APIKey is the remote credential used for both registration and business access.
	APIKey string
	// AccountID is username@hostname or an explicit override.
	AccountID string
	// Reader is the open read-only sessions.db projection.
	Reader *query.Reader
}

// New constructs a Channel Service; the caller starts its local or remote connection with Run.
// Remote connection failures do not affect local IPC readiness; local lifetime termination also stops the collector.
// Its file handler serves derived media from HOME/files without uploading it to morning storage.
func New(opts Options) (*channel.Service, error) {
	spec, ok := base.LookupLocalAgent(opts.Agent)
	if !ok {
		return nil, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	stateDir := ""
	if os.Getenv("MORNING_CHANNEL_SUPERVISED") != "1" {
		if err := validateStateDir(opts.Home); err != nil {
			return nil, err
		}
		stateDir = filepath.Join(opts.Home, "connections")
	}
	displayName := DisplayName(opts.AccountID)
	selfID := provider.UserSenderID(opts.AccountID)
	service, err := channel.New(channel.Config{
		MorningURL: opts.Server,
		Key:        opts.APIKey,
		Info: channelmodel.Info{
			ChannelType: spec.ChannelType,
			AccountID:   opts.AccountID,
			DisplayName: displayName,
			SelfID:      selfID,
		},
		StateDir: stateDir,
	})
	if err != nil {
		return nil, err
	}
	tools := &toolset{
		reader:      opts.Reader,
		displayName: displayName,
		selfID:      selfID,
		files:       fileServer{home: opts.Home},
	}
	if err := tools.register(service); err != nil {
		return nil, err
	}
	if err := service.Files(tools.files); err != nil {
		return nil, err
	}
	return service, nil
}

// validateStateDir rejects links and unexpected types for the connection directory.
func validateStateDir(home string) error {
	dir := filepath.Join(home, "connections")
	info, err := os.Lstat(dir)
	if stderrors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errConnectionsUnsafe.Wrap(err, "Cannot create HOME/connections")
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return errConnectionsUnsafe.Wrap(err, "Cannot inspect HOME/connections")
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errConnectionsUnsafe.New("HOME/connections must be a directory, not a symlink or special file")
	}
	return nil
}

// DisplayName defaults to the hostname part of accountID, used by SDK registration and channel.info.
// An explicit accountID without "@" is displayed unchanged, without inferring from the username.
func DisplayName(accountID string) string {
	if index := strings.LastIndexByte(accountID, '@'); index >= 0 && index+1 < len(accountID) {
		return accountID[index+1:]
	}
	return accountID
}
