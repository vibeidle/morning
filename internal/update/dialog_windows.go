//go:build windows

package update

import (
	"encoding/binary"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/vibeidle/morning/internal/desktop/locales"
)

var (
	dialogComctl32           = windows.NewLazySystemDLL("comctl32.dll")
	procTaskDialogIndirect   = dialogComctl32.NewProc("TaskDialogIndirect")
	dialogKernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procGetModuleHandleW     = dialogKernel32.NewProc("GetModuleHandleW")
	procGetUserDefaultUILang = dialogKernel32.NewProc("GetUserDefaultUILanguage")
	procLoadImageW           = installUser32.NewProc("LoadImageW")
	procDestroyIcon          = installUser32.NewProc("DestroyIcon")
	procSendMessageW         = installUser32.NewProc("SendMessageW")
)

const (
	taskDialogConfigSize = 160
	taskDialogButtonSize = 12

	tdfUseHiconMain             = 0x00000002
	tdfAllowDialogCancellation  = 0x00000008
	tdfShowProgressBar          = 0x00000200
	tdfCallbackTimer            = 0x00000800
	tdfPositionRelativeToWindow = 0x00001000
	tdcbCancelButton            = 0x00000008

	tdnCreated       = 0
	tdnButtonClicked = 2
	tdnTimer         = 4

	tdmClickButton         = 0x0400 + 102
	tdmSetProgressBarRange = 0x0400 + 105
	tdmSetProgressBarPos   = 0x0400 + 106
	tdmEnableButton        = 0x0400 + 111
	tdmUpdateElementText   = 0x0400 + 114
	tdeContent             = 0

	idCancel                 = 2
	idInstallPromptPrimary   = 1001
	idInstallPromptSecondary = 1002

	imageIcon      = 1
	lrDefaultColor = 0x0000
	lrDefSize      = 0x0040
	langChineseID  = 0x04
)

type taskDialogButton struct {
	id   int32
	text string
}

type taskDialogParams struct {
	flags            uint32
	commonButtons    uint32
	windowTitle      string
	mainIcon         uintptr
	mainInstruction  string
	content          string
	buttons          []taskDialogButton
	defaultButton    int32
	verificationText string
	callback         uintptr
}

type taskDialogEncoded struct {
	buf      [taskDialogConfigSize]byte
	keepUTF  []*uint16
	btnBytes []byte
}

func encodeTaskDialogConfig(p taskDialogParams) (taskDialogEncoded, error) {
	var enc taskDialogEncoded
	binary.LittleEndian.PutUint32(enc.buf[0:4], taskDialogConfigSize)
	binary.LittleEndian.PutUint32(enc.buf[20:24], p.flags)
	binary.LittleEndian.PutUint32(enc.buf[24:28], p.commonButtons)

	putStr := func(offset int, s string) error {
		if s == "" {
			return nil
		}
		ptr, err := windows.UTF16PtrFromString(s)
		if err != nil {
			return err
		}
		enc.keepUTF = append(enc.keepUTF, ptr)
		binary.LittleEndian.PutUint64(enc.buf[offset:offset+8], uint64(uintptr(unsafe.Pointer(ptr))))
		return nil
	}

	if err := putStr(28, p.windowTitle); err != nil {
		return enc, err
	}
	if p.mainIcon != 0 {
		binary.LittleEndian.PutUint64(enc.buf[36:44], uint64(p.mainIcon))
	}
	if err := putStr(44, p.mainInstruction); err != nil {
		return enc, err
	}
	if err := putStr(52, p.content); err != nil {
		return enc, err
	}
	if len(p.buttons) > 0 {
		enc.btnBytes = make([]byte, len(p.buttons)*taskDialogButtonSize)
		for i, btn := range p.buttons {
			ptr, err := windows.UTF16PtrFromString(btn.text)
			if err != nil {
				return enc, err
			}
			enc.keepUTF = append(enc.keepUTF, ptr)
			base := i * taskDialogButtonSize
			binary.LittleEndian.PutUint32(enc.btnBytes[base:base+4], uint32(btn.id))
			binary.LittleEndian.PutUint64(enc.btnBytes[base+4:base+12], uint64(uintptr(unsafe.Pointer(ptr))))
		}
		binary.LittleEndian.PutUint32(enc.buf[60:64], uint32(len(p.buttons)))
		binary.LittleEndian.PutUint64(enc.buf[64:72], uint64(uintptr(unsafe.Pointer(&enc.btnBytes[0]))))
		binary.LittleEndian.PutUint32(enc.buf[72:76], uint32(p.defaultButton))
	}
	if err := putStr(92, p.verificationText); err != nil {
		return enc, err
	}
	if p.callback != 0 {
		binary.LittleEndian.PutUint64(enc.buf[140:148], uint64(p.callback))
	}
	return enc, nil
}

func windowsUILocale() string {
	langID, _, _ := procGetUserDefaultUILang.Call()
	if uint16(langID)&0x03FF == langChineseID {
		return "zh-Hans"
	}
	return "en"
}

func loadAppDialogIcon() uintptr {
	mod, _, _ := procGetModuleHandleW.Call(0)
	if mod == 0 {
		return 0
	}
	icon, _, _ := procLoadImageW.Call(mod, 1, imageIcon, 0, 0, lrDefaultColor|lrDefSize)
	return icon
}

func showInstallPromptDialog(req InstallPrompt) InstallPromptResult {
	msgs := locales.In(windowsUILocale())
	var instruction, body, primaryLabel, secondaryLabel, verifyLabel string
	switch req.Mode {
	case InstallPromptUpgrade:
		instruction = msgs.WinUpgradeTitle(req.CurrentVersion)
		if req.InstalledVersion != "" {
			body = msgs.WinUpgradeBody(req.InstalledVersion, req.TargetDir, req.CurrentVersion)
		} else {
			body = msgs.WinUpgradeBodyUnknown(req.TargetDir, req.CurrentVersion)
		}
		primaryLabel = msgs.WinUpgradeAction()
		secondaryLabel = msgs.WinUpgradeOpenInstalled()
		verifyLabel = msgs.WinUpgradeDeleteCurrent()
	default:
		instruction = msgs.WinInstallTitle()
		body = msgs.WinInstallBody(req.TargetDir)
		primaryLabel = msgs.WinInstallAction()
		secondaryLabel = msgs.WinInstallRunHere()
		verifyLabel = msgs.WinInstallDeleteCurrent()
	}

	if procTaskDialogIndirect.Find() != nil {
		if showYesNoDialog("morning", instruction+"\n\n"+body) {
			return InstallPromptResult{Action: InstallActionInstall}
		}
		if req.Mode == InstallPromptUpgrade {
			return InstallPromptResult{Action: InstallActionOpenInstalled}
		}
		return InstallPromptResult{Action: InstallActionRunHere}
	}

	icon := loadAppDialogIcon()
	if icon != 0 {
		defer procDestroyIcon.Call(icon)
	}
	flags := uint32(tdfAllowDialogCancellation | tdfPositionRelativeToWindow)
	if icon != 0 {
		flags |= tdfUseHiconMain
	}
	enc, err := encodeTaskDialogConfig(taskDialogParams{
		flags:           flags,
		windowTitle:     "morning",
		mainIcon:        icon,
		mainInstruction: instruction,
		content:         body,
		buttons: []taskDialogButton{
			{id: idInstallPromptPrimary, text: primaryLabel},
			{id: idInstallPromptSecondary, text: secondaryLabel},
		},
		defaultButton:    idInstallPromptPrimary,
		verificationText: verifyLabel,
	})
	if err != nil {
		return InstallPromptResult{Action: InstallActionCancel}
	}

	var clicked int32
	var verified int32
	hr, _, _ := procTaskDialogIndirect.Call(
		uintptr(unsafe.Pointer(&enc.buf[0])),
		uintptr(unsafe.Pointer(&clicked)),
		0,
		uintptr(unsafe.Pointer(&verified)),
	)
	runtime.KeepAlive(enc)
	if int32(hr) < 0 {
		if showYesNoDialog("morning", instruction+"\n\n"+body) {
			return InstallPromptResult{Action: InstallActionInstall}
		}
		if req.Mode == InstallPromptUpgrade {
			return InstallPromptResult{Action: InstallActionOpenInstalled}
		}
		return InstallPromptResult{Action: InstallActionRunHere}
	}

	switch clicked {
	case idInstallPromptPrimary:
		return InstallPromptResult{Action: InstallActionInstall, DeleteSource: verified != 0}
	case idInstallPromptSecondary:
		if req.Mode == InstallPromptUpgrade {
			return InstallPromptResult{Action: InstallActionOpenInstalled}
		}
		return InstallPromptResult{Action: InstallActionRunHere}
	default:
		return InstallPromptResult{Action: InstallActionCancel}
	}
}

type progressDialogState struct {
	mu           sync.Mutex
	work         func(report func(percent int, message string)) error
	percent      int
	message      string
	shownPercent int
	shownMessage string
	started      bool
	done         bool
	closing      bool
	err          error
	finished     chan struct{}
}

func (s *progressDialogState) isDone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

func (s *progressDialogState) start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go func() {
		defer close(s.finished)
		err := s.work(func(percent int, message string) {
			s.mu.Lock()
			if percent > s.percent {
				s.percent = min(percent, 100)
			}
			if message != "" {
				s.message = message
			}
			s.mu.Unlock()
		})
		s.mu.Lock()
		s.err = err
		s.percent = 100
		s.done = true
		s.mu.Unlock()
	}()
}

var (
	progressDialogMu      sync.Mutex
	activeProgressDialog  *progressDialogState
	progressCallbackOnce  sync.Once
	progressCallbackEntry uintptr
)

func progressTaskDialogCallback() uintptr {
	progressCallbackOnce.Do(func() {
		progressCallbackEntry = syscall.NewCallback(handleProgressTaskDialogEvent)
	})
	return progressCallbackEntry
}

func handleProgressTaskDialogEvent(hwnd, notification, _, _, _ uintptr) uintptr {
	progressDialogMu.Lock()
	state := activeProgressDialog
	progressDialogMu.Unlock()
	if state == nil {
		return 0
	}
	switch uint32(notification) {
	case tdnCreated:
		_, _, _ = procSendMessageW.Call(hwnd, tdmSetProgressBarRange, 0, uintptr(100<<16))
		_, _, _ = procSendMessageW.Call(hwnd, tdmSetProgressBarPos, 0, 0)
		_, _, _ = procSendMessageW.Call(hwnd, tdmEnableButton, idCancel, 0)
		state.start()
		return 0
	case tdnButtonClicked:
		if !state.isDone() {
			return 1
		}
		return 0
	case tdnTimer:
		state.mu.Lock()
		pct := state.percent
		msg := state.message
		done := state.done
		needPos := pct != state.shownPercent
		needMsg := msg != "" && msg != state.shownMessage
		needClose := done && !state.closing
		if needPos {
			state.shownPercent = pct
		}
		if needMsg {
			state.shownMessage = msg
		}
		if needClose {
			state.closing = true
		}
		state.mu.Unlock()

		if needPos {
			_, _, _ = procSendMessageW.Call(hwnd, tdmSetProgressBarPos, uintptr(pct), 0)
		}
		if needMsg {
			if ptr, err := windows.UTF16PtrFromString(msg); err == nil {
				_, _, _ = procSendMessageW.Call(hwnd, tdmUpdateElementText, tdeContent, uintptr(unsafe.Pointer(ptr)))
				runtime.KeepAlive(ptr)
			}
		}
		if needClose {
			_, _, _ = procSendMessageW.Call(hwnd, tdmSetProgressBarPos, 100, 0)
			_, _, _ = procSendMessageW.Call(hwnd, tdmClickButton, idCancel, 0)
		}
		return 0
	default:
		return 0
	}
}

func runTaskDialogProgress(instruction, initialMessage string, work func(report func(percent int, message string)) error) error {
	if procTaskDialogIndirect.Find() != nil {
		return work(func(int, string) {})
	}
	state := &progressDialogState{
		work:         work,
		message:      initialMessage,
		shownMessage: initialMessage,
		finished:     make(chan struct{}),
	}
	progressDialogMu.Lock()
	activeProgressDialog = state
	progressDialogMu.Unlock()
	defer func() {
		progressDialogMu.Lock()
		if activeProgressDialog == state {
			activeProgressDialog = nil
		}
		progressDialogMu.Unlock()
	}()

	icon := loadAppDialogIcon()
	if icon != 0 {
		defer procDestroyIcon.Call(icon)
	}
	flags := uint32(tdfShowProgressBar | tdfCallbackTimer | tdfPositionRelativeToWindow)
	if icon != 0 {
		flags |= tdfUseHiconMain
	}
	enc, err := encodeTaskDialogConfig(taskDialogParams{
		flags:           flags,
		commonButtons:   tdcbCancelButton,
		windowTitle:     "morning",
		mainIcon:        icon,
		mainInstruction: instruction,
		content:         initialMessage,
		callback:        progressTaskDialogCallback(),
	})
	if err != nil {
		return work(func(int, string) {})
	}

	_, _, _ = procTaskDialogIndirect.Call(uintptr(unsafe.Pointer(&enc.buf[0])), 0, 0, 0)
	runtime.KeepAlive(enc)

	state.mu.Lock()
	started := state.started
	state.mu.Unlock()
	if !started {
		return work(func(int, string) {})
	}
	<-state.finished
	return state.err
}
