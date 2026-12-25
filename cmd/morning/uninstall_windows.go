//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"

	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"

	collectorconfig "github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/update"
)

const (
	mbYesNo           = 0x00000004
	mbIconQuestion    = 0x00000020
	mbIconInformation = 0x00000040
	idYes             = 6
)

func uninstallCommand(started *bool) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Uninstall morning from Windows while keeping your data directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			*started = true
			home, _ := collectorconfig.ResolveRoot()
			guiMode := isUninstallGUIMode(cmd.OutOrStdout(), cmd.ErrOrStderr())
			if !yes && guiMode {
				prompt := "Uninstall morning?\n\nYour data directory will be preserved."
				if home != "" {
					prompt = fmt.Sprintf("Uninstall morning?\n\nYour data directory (%s) will be preserved.", home)
				}
				if !showUninstallConfirmDialog("morning", prompt) {
					return nil
				}
			}
			res, err := update.Uninstall(cmd.Context(), update.UninstallOptions{
				HomeDir:         home,
				DeferSelfDelete: guiMode,
			})
			if err != nil {
				if guiMode {
					showStartupFatalDialog(cmd.OutOrStdout(), cmd.ErrOrStderr(), "morning", err.Error())
				}
				return err
			}
			msg := fmt.Sprintf("morning has been uninstalled from %s.", res.InstallDir)
			if res.HomeDir != "" {
				msg = fmt.Sprintf("%s\nYour data directory was preserved at: %s", msg, res.HomeDir)
			}
			if guiMode {
				showUninstallInfoDialog("morning", msg)
				if err := res.SchedulePendingDeletes(); err != nil {
					showStartupFatalDialog(cmd.OutOrStdout(), cmd.ErrOrStderr(), "morning", err.Error())
					return err
				}
				return nil
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), msg)
			return err
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation prompt")
	return cmd
}

func isUninstallGUIMode(stdout, stderr io.Writer) bool {
	if stdout != os.Stdout || stderr != os.Stderr {
		return false
	}
	consoleWindow, _, _ := procGetConsoleWindow.Call()
	stdoutType, _ := syscall.GetFileType(syscall.Stdout)
	stderrType, _ := syscall.GetFileType(syscall.Stderr)
	return shouldShowStartupFatalDialog(consoleWindow != 0, stdoutType, stderrType)
}

func showUninstallConfirmDialog(title, message string) bool {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return false
	}
	ret, _, _ := procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbYesNo|mbIconQuestion|mbSetForeground,
	)
	return ret == idYes
}

func showUninstallInfoDialog(title, message string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	_, _, _ = procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbOK|mbIconInformation|mbSetForeground,
	)
}
