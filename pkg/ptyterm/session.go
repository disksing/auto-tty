package ptyterm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	contextSwitchStreak     = 2
	maxTranscriptChars      = 12000
	maxObserveBufferChars   = 8000
	observeLineIdleDelay    = 700 * time.Millisecond
	observeLineNoOutTimeout = 1500 * time.Millisecond
)

// promptTailRegexp matches a shell prompt at the end of normalized output.
// Covers bash ($), root (#), zsh/fish (%) in line mode only.
var promptTailRegexp = regexp.MustCompile(`[\$#%]\s*$`)

var redrawANSIRegexp = regexp.MustCompile(`\x1b\[[0-9;?]*[ABCDHfJK]`)

// ContextMode indicates whether the terminal is in line-oriented or
// full-screen mode.
type ContextMode int

const (
	ContextLine ContextMode = iota
	ContextScreen
)

// PtyControl owns a PTY shell process, its View, and I/O operations.
type PtyControl struct {
	view     *View
	ptyFile  *os.File
	shellCmd *exec.Cmd

	mu            sync.Mutex
	outputWatcher chan string
	transcript    string
	altScreen     bool
	contextMode   ContextMode
	screenStreak  int
	lineStreak    int

	observeBuffer   string
	observeLastAt   time.Time
	lineSyncPending bool
	lineSyncAt      time.Time
}

// NewPtyControl creates a PtyControl with an embedded View.
func NewPtyControl(onRedraw func()) *PtyControl {
	return &PtyControl{
		view: NewView(onRedraw),
	}
}

// View returns the terminal view for UI layout and focus.
func (s *PtyControl) View() *View {
	return s.view
}

// StartShell launches an interactive shell and attaches it to the PTY.
func (s *PtyControl) StartShell(ctx context.Context, shell string) error {
	cmd, file, err := StartShell(ctx, shell)
	if err != nil {
		return err
	}
	s.shellCmd = cmd
	s.ptyFile = file
	s.view.SetPTYFile(file)
	return nil
}

// Shutdown closes the PTY and kills the shell process.
func (s *PtyControl) Shutdown() {
	if s.ptyFile != nil {
		_ = s.ptyFile.Close()
	}
	if s.shellCmd != nil && s.shellCmd.Process != nil {
		_ = s.shellCmd.Process.Kill()
	}
}

// ContextSnapshot returns the current terminal context mode.
func (s *PtyControl) ContextSnapshot() ContextMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contextMode
}

// TranscriptSnapshot returns a copy of the accumulated transcript.
func (s *PtyControl) TranscriptSnapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transcript
}

// AppendTranscript adds a chunk to the transcript buffer.
func (s *PtyControl) AppendTranscript(chunk string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transcript += chunk
	if len(s.transcript) > maxTranscriptChars {
		s.transcript = s.transcript[len(s.transcript)-maxTranscriptChars:]
	}
}

// ResetTerminalState clears transcript and resets context tracking.
func (s *PtyControl) ResetTerminalState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transcript = ""
	s.contextMode = ContextLine
	s.altScreen = false
	s.screenStreak = 0
	s.lineStreak = 0
}

// observeRawChunk detects alt-screen transitions and updates context mode.
func (s *PtyControl) observeRawChunk(rawChunk string) {
	if rawChunk == "" {
		return
	}

	altEnter := strings.Contains(rawChunk, "\x1b[?1049h")
	altLeave := strings.Contains(rawChunk, "\x1b[?1049l")
	redrawSignals := len(redrawANSIRegexp.FindAllString(rawChunk, -1))

	s.mu.Lock()
	defer s.mu.Unlock()

	if altEnter {
		s.altScreen = true
		s.contextMode = ContextScreen
		s.screenStreak = contextSwitchStreak
		s.lineStreak = 0
	}
	if altLeave {
		s.altScreen = false
	}

	if s.altScreen || redrawSignals >= 2 {
		s.screenStreak++
		s.lineStreak = 0
		if s.screenStreak >= contextSwitchStreak {
			s.contextMode = ContextScreen
		}
		return
	}

	if redrawSignals == 0 {
		s.lineStreak++
		s.screenStreak = 0
		if s.lineStreak >= contextSwitchStreak {
			s.contextMode = ContextLine
		}
	}
}

// ReadLoop reads PTY output in a blocking loop.
// It writes raw bytes to the View, tracks terminal context mode,
// accumulates transcript, and broadcasts normalized chunks.
// onChunk is called with normalized output (for observe buffering etc.).
// onError is called on fatal read errors.
func (s *PtyControl) ReadLoop(onChunk func(string), onError func(error)) {
	buf := make([]byte, 4096)
	for {
		n, err := s.ptyFile.Read(buf)
		if n > 0 {
			rawChunk := string(buf[:n])
			s.observeRawChunk(rawChunk)
			s.view.WriteBytes(buf[:n])

			chunk := NormalizeChunk(rawChunk)
			if chunk != "" {
				s.AppendTranscript(chunk)
				s.broadcastOutput(chunk)
				if onChunk != nil {
					onChunk(chunk)
				}
			}
		}
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
				return
			}
			if onError != nil {
				onError(err)
			}
			return
		}
	}
}

// SendKeys parses a key sequence and writes it to the PTY.
func (s *PtyControl) SendKeys(sequence string) error {
	if s.ptyFile == nil {
		return errors.New("pty not ready")
	}
	bytesToSend, err := ParseKeySequence(sequence)
	if err != nil {
		return err
	}
	if len(bytesToSend) == 0 {
		return nil
	}
	_, err = s.ptyFile.Write(bytesToSend)
	return err
}

// SendRawBytes writes raw bytes to the PTY.
func (s *PtyControl) SendRawBytes(data []byte) error {
	if s.ptyFile == nil {
		return errors.New("pty not ready")
	}
	_, err := s.ptyFile.Write(data)
	return err
}

// ExecuteAction sends a key sequence to the PTY and captures the resulting
// terminal output. keyGap is the delay after sending keys before reading.
func (s *PtyControl) ExecuteAction(ctx context.Context, keys string, keyGap time.Duration) (string, error) {
	keys = strings.TrimSpace(keys)
	if keys == "" {
		return "", nil
	}

	outputCh, cleanup := s.startOutputCapture()
	defer cleanup()

	if err := s.SendKeys(keys); err != nil {
		return "", err
	}
	time.Sleep(keyGap)

	return s.collectOutput(ctx, outputCh), nil
}

func (s *PtyControl) broadcastOutput(chunk string) {
	s.mu.Lock()
	ch := s.outputWatcher
	s.mu.Unlock()

	if ch != nil {
		select {
		case ch <- chunk:
		default:
		}
	}
}

func (s *PtyControl) startOutputCapture() (<-chan string, func()) {
	ch := make(chan string, 256)
	s.mu.Lock()
	s.outputWatcher = ch
	s.mu.Unlock()
	cleanup := func() {
		s.mu.Lock()
		if s.outputWatcher == ch {
			s.outputWatcher = nil
		}
		s.mu.Unlock()
	}
	return ch, cleanup
}

func (s *PtyControl) collectOutput(ctx context.Context, outputCh <-chan string) string {
	var buffer strings.Builder
	idleTimer := time.NewTimer(300 * time.Millisecond)
	defer idleTimer.Stop()
	maxTimer := time.NewTimer(15 * time.Second)
	defer maxTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return strings.TrimSpace(buffer.String())
		case <-maxTimer.C:
			return strings.TrimSpace(buffer.String())
		case <-idleTimer.C:
			return strings.TrimSpace(buffer.String())
		case chunk, ok := <-outputCh:
			if !ok {
				return strings.TrimSpace(buffer.String())
			}
			if chunk == "" {
				continue
			}
			buffer.WriteString(chunk)

			// In line mode, a shell prompt at the end of output means the
			// command has finished. Skip this check in screen mode (e.g. vim)
			// because full-screen apps don't emit a classic shell prompt.
			s.mu.Lock()
			isLineMode := s.contextMode == ContextLine
			s.mu.Unlock()
			if isLineMode && promptTailRegexp.MatchString(strings.TrimRight(buffer.String(), " \t")) {
				return strings.TrimSpace(buffer.String())
			}

			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(300 * time.Millisecond)
		}
	}
}

// EnqueueObserveChunk appends a PTY output chunk to the observe buffer.
// In full-screen context, only the latest chunk is kept.
func (s *PtyControl) EnqueueObserveChunk(chunk string) {
	chunk = strings.TrimSpace(chunk)
	if chunk == "" {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.observeLastAt = time.Now()
	if s.contextMode == ContextScreen {
		s.observeBuffer = chunk
		if len(s.observeBuffer) > maxObserveBufferChars {
			s.observeBuffer = s.observeBuffer[len(s.observeBuffer)-maxObserveBufferChars:]
		}
		return
	}
	if s.observeBuffer != "" {
		s.observeBuffer += "\n"
	}
	s.observeBuffer += chunk
	if len(s.observeBuffer) > maxObserveBufferChars {
		s.observeBuffer = s.observeBuffer[len(s.observeBuffer)-maxObserveBufferChars:]
	}
}

// MarkLineSyncPending flags that a line-mode sync should be dispatched.
func (s *PtyControl) MarkLineSyncPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.contextMode != ContextLine {
		return
	}
	s.lineSyncPending = true
	s.lineSyncAt = time.Now()
}

// RequeueLineSyncPending re-flags a pending line sync (e.g. after failure).
func (s *PtyControl) RequeueLineSyncPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.contextMode != ContextLine {
		return
	}
	if s.lineSyncPending {
		return
	}
	s.lineSyncPending = true
	if s.lineSyncAt.IsZero() {
		s.lineSyncAt = time.Now()
	}
}

// TakeLinePayloadIfReady returns the buffered observe text when it is
// ready for dispatch (idle delay elapsed, sync pending, or prompt detected).
func (s *PtyControl) TakeLinePayloadIfReady() (string, bool) {
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.contextMode != ContextLine {
		return "", false
	}
	if !s.lineSyncPending {
		return "", false
	}

	buffer := strings.TrimSpace(s.observeBuffer)
	if buffer == "" {
		if !s.lineSyncAt.IsZero() && now.Sub(s.lineSyncAt) >= observeLineNoOutTimeout {
			s.lineSyncPending = false
			s.lineSyncAt = time.Time{}
		}
		return "", false
	}

	// Prompt at end of buffer means the command has finished: dispatch immediately
	// without waiting for the idle delay.
	promptReady := promptTailRegexp.MatchString(strings.TrimRight(buffer, " \t"))
	if !promptReady {
		if s.observeLastAt.IsZero() || now.Sub(s.observeLastAt) < observeLineIdleDelay {
			return "", false
		}
	}

	s.observeBuffer = ""
	s.lineSyncPending = false
	s.lineSyncAt = time.Time{}
	return buffer, true
}

// TakePayloadForContext returns the observe payload appropriate for the
// current context mode. In screen mode it includes a screen snapshot.
func (s *PtyControl) TakePayloadForContext(maxRows, maxCols int) string {
	s.mu.Lock()
	ctxMode := s.contextMode
	s.mu.Unlock()

	if ctxMode != ContextScreen {
		return s.TakeBuffer()
	}

	latest := s.TakeBuffer()
	if strings.TrimSpace(latest) == "" {
		return ""
	}

	screenText, cursorText := s.view.SnapshotForAI(maxRows, maxCols)
	if strings.TrimSpace(screenText) == "" {
		return latest
	}
	return strings.TrimSpace(fmt.Sprintf("[screen snapshot]\n%s\n%s", screenText, cursorText))
}

// TakeBuffer drains and returns the current observe buffer.
func (s *PtyControl) TakeBuffer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := strings.TrimSpace(s.observeBuffer)
	s.observeBuffer = ""
	return value
}

// PushBuffer prepends text back into the observe buffer (e.g. on retry).
func (s *PtyControl) PushBuffer(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observeBuffer == "" {
		s.observeBuffer = text
	} else {
		s.observeBuffer = text + "\n" + s.observeBuffer
	}
	if len(s.observeBuffer) > maxObserveBufferChars {
		s.observeBuffer = s.observeBuffer[len(s.observeBuffer)-maxObserveBufferChars:]
	}
}

// ResetObserveState clears the observe buffer and sync flags.
func (s *PtyControl) ResetObserveState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observeBuffer = ""
	s.observeLastAt = time.Time{}
	s.lineSyncPending = false
	s.lineSyncAt = time.Time{}
}
