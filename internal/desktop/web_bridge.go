package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"

	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning/model"
)

type WebBridge struct {
	client               *http.Client
	browserAddress       func(context.Context) (string, error)
	openBrowser          func(string) error
	copyText             func(string) error
	uploadMu             sync.Mutex
	uploads              map[int]map[string]webUploadFile
	chooseMu             sync.Mutex
	choosing             map[int]struct{}
	canOpenDialog        func() error
	ready                func(context.Context)
	downloads            chan webDownloadNotice
	downloadsDir         func() (string, error)
	revealItem           func(string) error
	openLogs             func(context.Context) error
	historyItems         [2]*mygo.MenuItem
	localeMu             sync.Mutex
	chosenLocale         func() string
	currentLocale        func() string
	preferredLanguages   func() []string
	confirmLocaleRestart func(*mygo.Window, string) bool
	allowLocaleLeave     func(context.Context, *mygo.Page) bool
	saveLocaleChoice     func(string)
	setLocaleLive        func(string)
	requestRestart       func()
	themeSource          func() mygo.ThemeSource
	setThemeSource       func(mygo.ThemeSource) error
	testNotify           func(context.Context, string, string, bool) error
	testTracker          *desktopTestTracker
	updates              *desktopUpdateController
}

const maxWebMemoryUpload = 20 << 20

var errWebUploadFolder = errors.New("folders and non-regular files cannot be uploaded")
var errWebUploadSize = errors.New("file exceeds 2 GiB")
var errWebUploadAppMoved = errors.New("app bundle is no longer available on disk")

type WebUploadFile struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
}

type WebUploadSelection struct {
	Files []WebUploadFile `json:"files,omitempty"`
	Error string          `json:"error,omitempty"`
}

func webUploadErrorCode(err error) string {
	switch {
	case errors.Is(err, errWebUploadFolder):
		return "folder"
	case errors.Is(err, errWebUploadSize):
		return "size"
	case errors.Is(err, errWebUploadAppMoved):
		return "app_moved"
	case err != nil:
		return "file"
	default:
		return ""
	}
}

type webUploadFile struct {
	path string
	name string
	info os.FileInfo
}

type WebUploadFrame struct {
	Progress int64        `json:"progress"`
	Total    int64        `json:"total"`
	Response *WebResponse `json:"response,omitempty"`
}

func (b *WebBridge) webFileDrop(ctx context.Context, window *mygo.Window, event *mygo.FileDropEvent) error {
	page := window.Page()
	if !trustedWebUploadOrigin(page.URL()) {
		return fmt.Errorf("not a trusted Web window")
	}
	files, err := b.issueWebFiles(ctx, window.ID(), event.Paths)
	notice := struct {
		Files []WebUploadFile `json:"files,omitempty"`
		Error string          `json:"error,omitempty"`
		X     int             `json:"x"`
		Y     int             `json:"y"`
	}{Files: files, Error: webUploadErrorCode(err), X: event.X, Y: event.Y}
	data, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	_, err = page.EvalContext(ctx, "window.dispatchEvent(new CustomEvent('morning:file-drop-handles',{detail:"+string(data)+"}))")
	return err
}

func trustedWebUploadOrigin(raw string) bool {
	_, ok := webReloadTarget(raw)
	return ok
}

func webUploadCaller(ctx context.Context) (*mygo.Window, *mygo.Page, error) {
	window, page := mygo.CallerWindow(ctx), mygo.CallerPage(ctx)
	if window == nil || page == nil || window.Page() != page {
		return nil, nil, fmt.Errorf("not a main Web window frame")
	}
	if !trustedWebUploadOrigin(page.URL()) {
		return nil, nil, fmt.Errorf("not a trusted Web window")
	}
	return window, page, nil
}

func (b *WebBridge) issueWebFiles(ctx context.Context, windowID int, paths []string) ([]WebUploadFile, error) {
	files := make([]WebUploadFile, 0, len(paths))
	issued := make(map[string]webUploadFile, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errWebUploadFolder
		}
		if info.Size() > 2<<30 {
			return nil, errWebUploadSize
		}
		var random [24]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, err
		}
		handle := hex.EncodeToString(random[:])
		name := filepath.Base(path)
		files = append(files, WebUploadFile{Handle: handle, Name: name, Size: info.Size()})
		issued[handle] = webUploadFile{path: path, name: name, info: info}
	}
	b.uploadMu.Lock()
	defer b.uploadMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.uploads == nil {
		b.uploads = make(map[int]map[string]webUploadFile)
	}
	if b.uploads[windowID] == nil {
		b.uploads[windowID] = make(map[string]webUploadFile)
	}
	maps.Copy(b.uploads[windowID], issued)
	return files, nil
}

func (b *WebBridge) forgetWebFiles(windowID int) {
	b.uploadMu.Lock()
	delete(b.uploads, windowID)
	b.uploadMu.Unlock()
}

func (b *WebBridge) takeWebFile(windowID int, handle string) (webUploadFile, bool) {
	b.uploadMu.Lock()
	defer b.uploadMu.Unlock()
	file, ok := b.uploads[windowID][handle]
	if ok {
		delete(b.uploads[windowID], handle)
		if len(b.uploads[windowID]) == 0 {
			delete(b.uploads, windowID)
		}
	}
	return file, ok
}

func (b *WebBridge) issueWebSelection(ctx context.Context, windowID int, paths []string) (WebUploadSelection, error) {
	files, err := b.issueWebFiles(ctx, windowID, paths)
	if err != nil {
		if ctx.Err() != nil {
			return WebUploadSelection{}, err
		}
		return WebUploadSelection{Error: webUploadErrorCode(err)}, nil
	}
	return WebUploadSelection{Files: files}, nil
}

func checkDarwinExecutableAvailable(executable func() (string, error), stat func(string) (os.FileInfo, error)) error {
	exe, err := executable()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return errWebUploadAppMoved
		}
		return nil
	}
	if _, err := stat(exe); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return errWebUploadAppMoved
	}
	return nil
}

func (b *WebBridge) nativeOpenDialogAvailable() error {
	if b.canOpenDialog != nil {
		return b.canOpenDialog()
	}
	if runtime.GOOS != "darwin" {
		return nil
	}
	return checkDarwinExecutableAvailable(os.Executable, os.Stat)
}

func (b *WebBridge) beginChooseFiles(windowID int) (func(), bool) {
	b.chooseMu.Lock()
	defer b.chooseMu.Unlock()
	if b.choosing == nil {
		b.choosing = make(map[int]struct{})
	}
	if _, active := b.choosing[windowID]; active {
		return nil, false
	}
	b.choosing[windowID] = struct{}{}
	var once sync.Once
	return func() {
		once.Do(func() {
			b.chooseMu.Lock()
			delete(b.choosing, windowID)
			b.chooseMu.Unlock()
		})
	}, true
}

func (b *WebBridge) chooseFilesForWindow(ctx context.Context, windowID int, open func() ([]string, error)) (WebUploadSelection, error) {
	if err := ctx.Err(); err != nil {
		return WebUploadSelection{}, err
	}
	if err := b.nativeOpenDialogAvailable(); err != nil {
		return WebUploadSelection{Error: webUploadErrorCode(err)}, nil
	}
	release, ok := b.beginChooseFiles(windowID)
	if !ok {
		return WebUploadSelection{Files: []WebUploadFile{}}, nil
	}
	defer release()
	paths, err := open()
	if err != nil {
		return WebUploadSelection{}, err
	}
	if len(paths) == 0 || ctx.Err() != nil {
		return WebUploadSelection{Files: []WebUploadFile{}}, ctx.Err()
	}
	return b.issueWebSelection(ctx, windowID, paths)
}

func (b *WebBridge) ChooseFiles(ctx context.Context) (WebUploadSelection, error) {
	window, _, err := webUploadCaller(ctx)
	if err != nil {
		return WebUploadSelection{}, err
	}
	return b.chooseFilesForWindow(ctx, window.ID(), func() ([]string, error) {
		return mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   window,
			Title:    locales.In(mygo.App.Locale()).WebWindowFile(),
			Multiple: true,
		})
	})
}

func applyWebViewHeaders(header http.Header, view, viewScope string) {
	if view != "" {
		header.Set("X-Morning-View", view)
	}
	if viewScope != "" {
		header.Set("X-Morning-View-Scope", viewScope)
	}
}

func (b *WebBridge) UploadFile(ctx context.Context, handle, view, viewScope string, frames *mygo.Channel[WebUploadFrame]) error {
	window, _, err := webUploadCaller(ctx)
	if err != nil {
		return err
	}
	return b.uploadIssuedFile(ctx, window.ID(), handle, view, viewScope, frames.Send)
}

func (b *WebBridge) uploadIssuedFile(ctx context.Context, windowID int, handle, view, viewScope string, send func(WebUploadFrame) error) error {
	file, ok := b.takeWebFile(windowID, handle)
	if !ok || handle == "" {
		return fmt.Errorf("unknown or already used upload handle")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(file.path)
	if err != nil || !os.SameFile(info, file.info) || info.Size() != file.info.Size() {
		return fmt.Errorf("selected file has changed")
	}
	opened, err := os.Open(file.path)
	if err != nil {
		return err
	}
	defer opened.Close()
	info, err = opened.Stat()
	if err != nil || !os.SameFile(info, file.info) || info.Size() != file.info.Size() {
		return fmt.Errorf("selected file has changed")
	}
	stopRead := context.AfterFunc(ctx, func() { _ = opened.Close() })
	defer stopRead()
	size := info.Size()
	progress := &webUploadProgress{ctx: ctx, file: opened, total: size, send: send}
	return b.uploadWebFile(ctx, file.name, mime.TypeByExtension(filepath.Ext(file.name)), size, progress, view, viewScope, func(result WebResponse) error {
		return send(WebUploadFrame{Progress: size, Total: size, Response: &result})
	})
}

func (b *WebBridge) uploadWebFile(ctx context.Context, name, contentType string, size int64, body io.Reader, view, viewScope string, respond func(WebResponse) error) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://socket/api/v1/fileaction/upload", body)
	if err != nil {
		return err
	}
	request.ContentLength = size
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("X-Content-Type", contentType)
	request.Header.Set("X-File-Name", name)
	request.Header.Set("X-File-Size", fmt.Sprint(size))
	applyWebViewHeaders(request.Header, view, viewScope)
	response, err := b.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 10<<20+1))
	if err != nil || len(data) > 10<<20 {
		return fmt.Errorf("upload response exceeds 10 MiB or failed to read")
	}
	return respond(WebResponse{Status: response.StatusCode, Text: http.StatusText(response.StatusCode), Header: webHeaders(response.Header), Body: base64.StdEncoding.EncodeToString(data)})
}

type webUploadProgress struct {
	ctx      context.Context
	file     io.Reader
	sent     int64
	total    int64
	reported int64
	send     func(WebUploadFrame) error
}

func (reader *webUploadProgress) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := reader.file.Read(buffer)
	reader.sent += int64(n)
	if reader.sent-reader.reported >= 8<<20 || err == io.EOF {
		reader.reported = reader.sent
		if reader.send(WebUploadFrame{Progress: reader.sent, Total: reader.total}) != nil {
			return n, context.Canceled
		}
	}
	return n, err
}

func (b *WebBridge) UploadBytes(ctx context.Context, name, contentType, encoded, view, viewScope string) (WebResponse, error) {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return WebResponse{}, err
	}
	data, err := decodeWebMemoryUpload(encoded, maxWebMemoryUpload)
	if err != nil {
		return WebResponse{}, err
	}
	var response WebResponse
	err = b.uploadWebFile(ctx, name, contentType, int64(len(data)), bytes.NewReader(data), view, viewScope, func(result WebResponse) error {
		response = result
		return nil
	})
	return response, err
}

func decodeWebMemoryUpload(encoded string, limit int) ([]byte, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(limit) {
		return nil, fmt.Errorf("oversized in-memory upload")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) > limit {
		return nil, fmt.Errorf("invalid or oversized in-memory upload")
	}
	return data, nil
}

type webDownloadNotice struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Action  string `json:"action,omitempty"`
	Path    string `json:"path,omitempty"`
}

type WebSaveResult struct {
	Name       string `json:"name,omitempty"`
	Path       string `json:"path,omitempty"`
	Status     int    `json:"status,omitempty"`
	StatusText string `json:"statusText,omitempty"`
	RequestID  string `json:"requestID,omitempty"`
	Body       string `json:"body,omitempty"`
}

func downloadNotice(path string, err error) webDownloadNotice {
	locale := mygo.App.Locale()
	labels, _ := webStrings(locale)
	messages := locales.In(locale)
	notice := webDownloadNotice{Type: "mygo:download"}
	if err != nil {
		notice.Message = messages.WebWindowDownloadFailed(err.Error())
		return notice
	}
	notice.Message = messages.WebWindowDownloaded(filepath.Base(path))
	notice.Action = labels["showInFolder"]
	notice.Path = path
	return notice
}

func (b *WebBridge) resolveDownloadsDir() (string, error) {
	if b.downloadsDir != nil {
		return b.downloadsDir()
	}
	return mygo.App.Path(mygo.PathDownloads)
}

func truncateUTF8Bytes(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	cut := 0
	for cut < len(value) {
		_, size := utf8.DecodeRuneInString(value[cut:])
		if cut+size > maxBytes {
			break
		}
		cut += size
	}
	return value[:cut]
}

func isWindowsReservedName(name string) bool {
	upper := strings.ToUpper(strings.TrimRight(name, " "))
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] >= '1' && upper[3] <= '9'
	}
	return false
}

func sanitizeDownloadName(raw string) string {
	return sanitizeDownloadNameForOS(raw, runtime.GOOS)
}

func sanitizeDownloadNameForOS(raw, goos string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == 0 || unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	base := path.Base(cleaned)
	base = strings.ReplaceAll(base, "/", "")
	base = strings.ReplaceAll(base, "\\", "")
	if goos == "windows" {
		base = strings.Map(func(r rune) rune {
			switch r {
			case '<', '>', ':', '"', '|', '?', '*':
				return '_'
			default:
				return r
			}
		}, base)
		base = strings.TrimRight(base, ". ")
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return "download"
	}
	if goos == "windows" {
		head := base
		if dot := strings.IndexByte(base, '.'); dot >= 0 {
			head = base[:dot]
		}
		if isWindowsReservedName(head) {
			base = "_" + base
		}
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem != "" && len(ext) <= 64 {
		base = truncateUTF8Bytes(stem, 255-len(ext)) + ext
	} else {
		base = truncateUTF8Bytes(base, 255)
	}
	if goos == "windows" {
		base = strings.TrimRight(base, ". ")
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return "download"
	}
	return base
}

func createUniqueDownloadFile(dir, name string) (*os.File, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	base := sanitizeDownloadName(name)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" || len(ext) > 64 {
		stem, ext = base, ""
	}
	for attempt := range 10_000 {
		candidate := base
		if attempt > 0 {
			suffix := fmt.Sprintf(" (%d)%s", attempt, ext)
			candidate = truncateUTF8Bytes(stem, 255-len(suffix)) + suffix
		}
		target, err := webDownloadPath(dir, filepath.Join(dir, candidate))
		if err != nil {
			return nil, "", err
		}
		file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return file, target, nil
		}
		if !os.IsExist(err) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("could not allocate unique download filename")
}

func (b *WebBridge) SaveChannelFile(ctx context.Context, channelID, ref, sha256, name, view, viewScope string) (WebSaveResult, error) {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return WebSaveResult{}, err
	}
	return b.saveChannelFile(ctx, channelID, ref, sha256, name, view, viewScope)
}

func (b *WebBridge) saveChannelFile(ctx context.Context, channelID, ref, sha256, name, view, viewScope string) (WebSaveResult, error) {
	if channelID == "" || channelID == "." || channelID == ".." {
		return WebSaveResult{}, fmt.Errorf("invalid channel ID")
	}
	if b.client == nil {
		return WebSaveResult{}, fmt.Errorf("local client is unavailable")
	}
	targetURL := "http://socket/api/v1/views/channel/" + url.PathEscape(channelID) + "/file?ref=" + url.QueryEscape(ref)
	if sha256 != "" {
		targetURL += "&sha256=" + url.QueryEscape(sha256)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return WebSaveResult{}, err
	}
	applyWebViewHeaders(request.Header, view, viewScope)
	response, err := b.client.Do(request)
	if err != nil {
		return WebSaveResult{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		if readErr != nil {
			return WebSaveResult{}, readErr
		}
		return WebSaveResult{
			Status:     response.StatusCode,
			StatusText: http.StatusText(response.StatusCode),
			RequestID:  response.Header.Get("X-Reqid"),
			Body:       string(body),
		}, nil
	}
	dir, err := b.resolveDownloadsDir()
	if err != nil {
		return WebSaveResult{}, err
	}
	file, finalPath, err := createUniqueDownloadFile(dir, name)
	if err != nil {
		return WebSaveResult{}, err
	}
	_, copyErr := io.Copy(file, response.Body)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || ctx.Err() != nil {
		_ = os.Remove(finalPath)
		if copyErr != nil {
			return WebSaveResult{}, copyErr
		}
		if closeErr != nil {
			return WebSaveResult{}, closeErr
		}
		return WebSaveResult{}, ctx.Err()
	}
	checkedPath, err := webDownloadPath(dir, finalPath)
	if err != nil {
		_ = os.Remove(finalPath)
		return WebSaveResult{}, err
	}
	finalPath = checkedPath
	if b.downloads != nil {
		select {
		case b.downloads <- downloadNotice(finalPath, nil):
		default:
		}
	}
	return WebSaveResult{Name: filepath.Base(finalPath), Path: finalPath}, nil
}

func (b *WebBridge) OpenExternal(ctx context.Context, rawURL string) error {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return err
	}
	return b.openExternalURL(rawURL)
}

func (b *WebBridge) openExternalURL(rawURL string) error {
	target := externalWebURL(rawURL)
	if target == "" {
		return fmt.Errorf("external URL is not allowed")
	}
	if b.openBrowser == nil {
		return fmt.Errorf("browser opener is unavailable")
	}
	return b.openBrowser(target)
}

func (b *WebBridge) Ready(ctx context.Context) {
	if b.ready != nil {
		b.ready(ctx)
	}
}

func (b *WebBridge) HistoryState(ctx context.Context, canGoBack, canGoForward bool) error {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return err
	}
	for index, enabled := range [2]bool{canGoBack, canGoForward} {
		if item := b.historyItems[index]; item != nil {
			item.SetEnabled(enabled)
		}
	}
	return nil
}

func (b *WebBridge) Reload(ctx context.Context) error {
	page := mygo.CallerPage(ctx)
	if page == nil {
		return fmt.Errorf("not a Web window")
	}
	target, ok := webReloadTarget(page.URL())
	if !ok {
		return fmt.Errorf("not a Web window")
	}
	return page.LoadURL(target)
}

func (b *WebBridge) ShowItemInFolder(ctx context.Context, path string) error {
	page := mygo.CallerPage(ctx)
	if page == nil || parsedWebOrigin(page.URL()) != webPreviewOrigin {
		return fmt.Errorf("not a Web window")
	}
	return b.showItemInFolder(path)
}

func (b *WebBridge) showItemInFolder(path string) error {
	downloads, err := b.resolveDownloadsDir()
	if err != nil {
		return err
	}
	path, err = webDownloadPath(downloads, path)
	if err != nil {
		return err
	}
	reveal := b.revealItem
	if reveal == nil {
		reveal = mygo.Shell.RevealItem
	}
	return reveal(path)
}

func webDownloadPath(downloads, path string) (string, error) {
	downloads, err := filepath.Abs(downloads)
	if err != nil {
		return "", err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(downloads, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("item is outside Downloads")
	}
	return path, nil
}

func (b *WebBridge) OpenLogs(ctx context.Context) error {
	page := mygo.CallerPage(ctx)
	if page == nil || !trustedWebBridgePage(page.URL()) || b.openLogs == nil {
		return fmt.Errorf("not a Web window")
	}
	return b.openLogs(ctx)
}

type WebBrowserAddress struct {
	Address string `json:"address"`
	Error   string `json:"error"`
}

func (b *WebBridge) BrowserAddress(ctx context.Context) (WebBrowserAddress, error) {
	page := mygo.CallerPage(ctx)
	if page == nil || !trustedWebBridgePage(page.URL()) || b.browserAddress == nil {
		return WebBrowserAddress{}, fmt.Errorf("not a Web window")
	}
	address, err := b.browserAddress(ctx)
	if err != nil {
		return WebBrowserAddress{Error: err.Error()}, nil
	}
	return WebBrowserAddress{Address: address}, nil
}

func (b *WebBridge) OpenAPIDocs(ctx context.Context) error {
	page := mygo.CallerPage(ctx)
	if page == nil || !trustedWebBridgePage(page.URL()) {
		return fmt.Errorf("not a Web window")
	}
	result, err := b.BrowserAddress(ctx)
	if err != nil {
		return err
	}
	return openAPIDocs(result, b.openBrowser)
}

func openAPIDocs(result WebBrowserAddress, openBrowser func(string) error) error {
	if result.Error != "" || result.Address == "" {
		if result.Error != "" {
			return fmt.Errorf("%s", result.Error)
		}
		return fmt.Errorf("browser address is unavailable")
	}
	if openBrowser == nil {
		return fmt.Errorf("browser opener is unavailable")
	}
	return openBrowser(strings.TrimRight(result.Address, "/") + "/docs")
}

func trustedWebBridgePage(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.User == nil && parsedWebOrigin(raw) == webPreviewOrigin
}

func trustedWebMainFrame(ctx context.Context) error {
	window, page := mygo.CallerWindow(ctx), mygo.CallerPage(ctx)
	if window == nil || page == nil || window.Page() != page || !trustedWebBridgePage(page.URL()) {
		return fmt.Errorf("not a trusted Web window")
	}
	return nil
}

// UpdateState returns the current desktop updater state to the trusted main Web frame.
func (b *WebBridge) UpdateState(ctx context.Context) (WebUpdateState, error) {
	if err := trustedWebMainFrame(ctx); err != nil {
		return WebUpdateState{}, err
	}
	return b.updateStateForCaller()
}

// CheckUpdate checks for and installs a signed desktop update for the trusted main Web frame.
func (b *WebBridge) CheckUpdate(ctx context.Context) (WebUpdateState, error) {
	if err := trustedWebMainFrame(ctx); err != nil {
		return WebUpdateState{}, err
	}
	return b.checkUpdateForCaller(ctx)
}

// RestartToUpdate requests a desktop restart after an update has finished installing.
func (b *WebBridge) RestartToUpdate(ctx context.Context) error {
	if err := trustedWebMainFrame(ctx); err != nil {
		return err
	}
	return b.restartToUpdateForCaller()
}

func (b *WebBridge) updateStateForCaller() (WebUpdateState, error) {
	if b.updates == nil {
		return WebUpdateState{}, fmt.Errorf("desktop updater is unavailable")
	}
	return b.updates.State(), nil
}

func (b *WebBridge) checkUpdateForCaller(ctx context.Context) (WebUpdateState, error) {
	if b.updates == nil {
		return WebUpdateState{}, fmt.Errorf("desktop updater is unavailable")
	}
	state, _, err := b.updates.CheckAndInstall(ctx)
	if err != nil && ctx.Err() != nil {
		return state, ctx.Err()
	}
	return state, nil
}

func (b *WebBridge) restartToUpdateForCaller() error {
	if b.updates == nil || !b.updates.State().CanRestart {
		return fmt.Errorf("no installed update is ready to restart")
	}
	if b.requestRestart == nil {
		return fmt.Errorf("restart is unavailable")
	}
	b.requestRestart()
	return nil
}

func (b *WebBridge) CopyBrowserAddress(ctx context.Context, address string) error {
	if _, err := b.checkedBrowserAddress(ctx, address); err != nil {
		return err
	}
	if b.copyText == nil {
		return fmt.Errorf("clipboard is unavailable")
	}
	return b.copyText(address)
}

func (b *WebBridge) OpenBrowserAddress(ctx context.Context, address string) error {
	if _, err := b.checkedBrowserAddress(ctx, address); err != nil {
		return err
	}
	if b.openBrowser == nil {
		return fmt.Errorf("browser opener is unavailable")
	}
	return b.openBrowser(address)
}

func (b *WebBridge) checkedBrowserAddress(ctx context.Context, address string) (string, error) {
	result, err := b.BrowserAddress(ctx)
	if err != nil {
		return "", err
	}
	if result.Error != "" || result.Address == "" || address != result.Address {
		return "", fmt.Errorf("browser address is unavailable")
	}
	return result.Address, nil
}

func (b *WebBridge) LocaleChoice(ctx context.Context) (string, error) {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return "", fmt.Errorf("not a trusted Web window")
	}
	chosen := b.chosenLocale
	if chosen == nil {
		chosen = mygo.App.ChosenLocale
	}
	return chosen(), nil
}

func (b *WebBridge) SetLocale(ctx context.Context, tag string) error {
	window, page, err := webUploadCaller(ctx)
	if err != nil {
		return fmt.Errorf("not a trusted Web window")
	}
	return b.setLocaleForCaller(ctx, window, page, tag)
}

func (b *WebBridge) setLocaleForCaller(ctx context.Context, window *mygo.Window, page *mygo.Page, tag string) error {
	if !supportedWebLocale(tag) {
		return fmt.Errorf("unsupported Web locale")
	}
	chosenFn := b.chosenLocale
	if chosenFn == nil {
		chosenFn = mygo.App.ChosenLocale
	}
	currentFn := b.currentLocale
	if currentFn == nil {
		currentFn = mygo.App.Locale
	}
	preferredFn := b.preferredLanguages
	if preferredFn == nil {
		preferredFn = mygo.App.PreferredLanguages
	}
	current := currentFn()
	var saved []string
	if tag != "" {
		saved = []string{tag}
	}
	next := launchProcessLocale("", saved, preferredFn(), i18n.Languages())
	if tag == chosenFn() && next == current {
		return nil
	}
	if next == current {
		liveFn := b.setLocaleLive
		if liveFn == nil {
			liveFn = mygo.App.SetLocale
		}
		liveFn(tag)
		return nil
	}
	if !b.localeMu.TryLock() {
		return nil
	}
	defer b.localeMu.Unlock()

	confirmFn := b.confirmLocaleRestart
	if confirmFn == nil {
		confirmFn = confirmLocaleRestartDialog
	}
	if !confirmFn(window, current) {
		return nil
	}
	allowLeaveFn := b.allowLocaleLeave
	if allowLeaveFn == nil {
		allowLeaveFn = allowWebPageLeave
	}
	if !allowLeaveFn(ctx, page) {
		return nil
	}
	saveFn := b.saveLocaleChoice
	if saveFn == nil {
		saveFn = saveBundleAppleLanguage
	}
	saveFn(tag)
	if b.requestRestart != nil {
		b.requestRestart()
	}
	return nil
}

func confirmLocaleRestartDialog(window *mygo.Window, currentLocale string) bool {
	messages := locales.In(currentLocale)
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:        window,
		Type:          mygo.MessageQuestion,
		Message:       messages.WebWindowRestartLanguage(),
		Buttons:       []string{messages.WebWindowRestartNow(), messages.Cancel()},
		DefaultButton: 0,
		CancelButton:  1,
	})
	return err == nil && result.Button == 0
}

func allowWebPageLeave(ctx context.Context, page *mygo.Page) bool {
	if page == nil {
		return true
	}
	value, err := page.EvalContext(ctx, `return typeof window.__morningCheckLeave === "function" ? await window.__morningCheckLeave() : true`)
	if err != nil {
		return false
	}
	allowed, ok := value.(bool)
	return ok && allowed
}

func supportedWebLocale(tag string) bool {
	return tag == "" || tag == "en" || tag == "zh-Hans"
}

// Theme returns the native app appearance preference ("system", "light", or "dark").
func (b *WebBridge) Theme(ctx context.Context) (string, error) {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return "", fmt.Errorf("not a trusted Web window")
	}
	return b.themeForCaller(), nil
}

// SetTheme validates and applies the native app appearance preference and persists it under MORNING_HOME.
func (b *WebBridge) SetTheme(ctx context.Context, mode string) error {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return fmt.Errorf("not a trusted Web window")
	}
	return b.setThemeForCaller(mode)
}

func (b *WebBridge) themeForCaller() string {
	readFn := b.themeSource
	if readFn == nil {
		readFn = mygo.Theme.Source
	}
	source, ok := parseAppearance(string(readFn()))
	if !ok {
		return string(mygo.ThemeSystem)
	}
	return string(source)
}

func (b *WebBridge) setThemeForCaller(mode string) error {
	source, ok := parseAppearance(mode)
	if !ok {
		return fmt.Errorf("unsupported appearance mode")
	}
	if b.setThemeSource == nil {
		return fmt.Errorf("theme persistence is unavailable")
	}
	return b.setThemeSource(source)
}

// TestNotification sends a native desktop test notification and reports real OS permission denials.
func (b *WebBridge) TestNotification(ctx context.Context, title, body string, silent bool) (DesktopNotificationTestResult, error) {
	if _, _, err := webUploadCaller(ctx); err != nil {
		return DesktopNotificationTestResult{}, fmt.Errorf("not a trusted Web window")
	}
	if b.testTracker != nil {
		b.testTracker.mark(time.Now())
	}
	notifyFn := b.testNotify
	if notifyFn == nil {
		notifyFn = func(ctx context.Context, title, body string, silent bool) error {
			return showMygoNotification(ctx, model.NotificationEventPayload{
				ID:      "morning:desktop-test",
				Title:   title,
				Summary: body,
				Silent:  silent,
			}, nil)
		}
	}
	showCtx, cancel := context.WithTimeout(ctx, desktopNotificationShowBudget)
	defer cancel()
	err := notifyFn(showCtx, title, body, silent)
	return classifyDesktopNotificationError(err), nil
}

type WebResponse struct {
	Status int               `json:"status"`
	Text   string            `json:"statusText"`
	Header map[string]string `json:"headers"`
	Body   string            `json:"body"`
}

type WebStreamFrame struct {
	Status int               `json:"status"`
	Text   string            `json:"statusText"`
	Header map[string]string `json:"headers"`
	Data   string            `json:"data,omitempty"`
	Error  string            `json:"error,omitempty"`
	Done   bool              `json:"done,omitempty"`
}

func (b *WebBridge) Request(ctx context.Context, method, path string, headers map[string]string, body string) (WebResponse, error) {
	if !strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "//") {
		return WebResponse{}, fmt.Errorf("invalid local API path")
	}
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil || len(data) > 10<<20 {
		return WebResponse{}, fmt.Errorf("invalid or oversized request body")
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://socket"+path, strings.NewReader(string(data)))
	if err != nil {
		return WebResponse{}, err
	}
	for name, value := range headers {
		if !strings.EqualFold(name, "Cookie") && !strings.EqualFold(name, "Host") && !strings.EqualFold(name, "Content-Length") {
			request.Header.Set(name, value)
		}
	}
	response, err := b.client.Do(request)
	if err != nil {
		return WebResponse{}, err
	}
	defer response.Body.Close()
	data, err = io.ReadAll(io.LimitReader(response.Body, 10<<20+1))
	if err != nil || len(data) > 10<<20 {
		return WebResponse{}, fmt.Errorf("local API response exceeds 10 MiB or failed to read")
	}
	return WebResponse{Status: response.StatusCode, Text: http.StatusText(response.StatusCode), Header: webHeaders(response.Header), Body: base64.StdEncoding.EncodeToString(data)}, nil
}

func webHeaders(headers http.Header) map[string]string {
	values := make(map[string]string, len(headers))
	for name, all := range headers {
		values[name] = strings.Join(all, ", ")
	}
	return values
}

func (b *WebBridge) Stream(ctx context.Context, path string, headers map[string]string, body string, frames *mygo.Channel[WebStreamFrame]) error {
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil || !strings.HasPrefix(path, "/api/v1/chat/messages") || len(data) > 10<<20 {
		return fmt.Errorf("invalid or oversized chat request")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://socket"+path, strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	for name, value := range headers {
		if !strings.EqualFold(name, "Cookie") && !strings.EqualFold(name, "Host") && !strings.EqualFold(name, "Content-Length") {
			request.Header.Set(name, value)
		}
	}
	response, err := b.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if err := frames.Send(WebStreamFrame{Status: response.StatusCode, Text: http.StatusText(response.StatusCode), Header: webHeaders(response.Header)}); err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		payload, readErr := io.ReadAll(io.LimitReader(response.Body, 10<<20+1))
		if readErr != nil || len(payload) > 10<<20 {
			return fmt.Errorf("chat error response exceeds 10 MiB")
		}
		return frames.Send(WebStreamFrame{Data: base64.StdEncoding.EncodeToString(payload), Done: true})
	}
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := response.Body.Read(buffer)
		if n != 0 {
			if err := frames.Send(WebStreamFrame{Data: base64.StdEncoding.EncodeToString(buffer[:n])}); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return frames.Send(WebStreamFrame{Done: true})
		}
		if readErr != nil {
			_ = frames.Send(WebStreamFrame{Error: readErr.Error(), Done: true})
			return readErr
		}
	}
}

func dialWebEvents(ctx context.Context, client *http.Client) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, "ws://socket/api/v1/events", &websocket.DialOptions{
		HTTPClient: client,
		HTTPHeader: http.Header{"Origin": {"http://socket"}},
	})
}

func forwardWebEventFrames(ctx context.Context, notices <-chan webDownloadNotice, frames <-chan string, send func(string) error) bool {
	for {
		select {
		case data, ok := <-frames:
			if !ok {
				return false
			}
			if send(data) != nil {
				return false
			}
		case notice := <-notices:
			data, _ := json.Marshal(notice)
			if send(string(data)) != nil {
				return false
			}
		case <-ctx.Done():
			return true
		}
	}
}

func (b *WebBridge) Events(ctx context.Context, messages *mygo.Channel[string]) error {
	return streamWebEvents(ctx, func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		return dialWebEvents(ctx, b.client)
	}, b.downloads, messages.Send, 500*time.Millisecond, 2*time.Second)
}

func streamWebEvents(ctx context.Context, dial func(context.Context) (*websocket.Conn, *http.Response, error), downloads <-chan webDownloadNotice, send func(string) error, initialWait, maxWait time.Duration) error {
	wait := initialWait
	notifiedClose := false
	for ctx.Err() == nil {
		connection, response, err := dial(ctx)
		if err != nil && response != nil && response.Body != nil {
			response.Body.Close()
		}
		if err == nil {
			if response != nil && response.Body != nil {
				response.Body.Close()
			}
			connection.SetReadLimit(4 << 20)
			wait = initialWait
			notifiedClose = false
			if send(`{"type":"mygo:open"}`) != nil {
				connection.CloseNow()
				return nil
			}
			readCtx, cancelRead := context.WithCancel(ctx)
			frames := make(chan string)
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				defer close(frames)
				for {
					_, data, readErr := connection.Read(readCtx)
					if readErr != nil {
						return
					}
					select {
					case frames <- string(data):
					case <-readCtx.Done():
						return
					}
				}
			}()
			_ = forwardWebEventFrames(ctx, downloads, frames, send)
			cancelRead()
			connection.CloseNow()
			<-readDone
		}
		if ctx.Err() == nil && !notifiedClose {
			notifiedClose = true
			if send(`{"type":"mygo:close"}`) != nil {
				return nil
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		wait = min(wait*2, maxWait)
	}
	return nil
}
