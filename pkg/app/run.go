package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/disksing/auto-tty/pkg/config"
	"github.com/disksing/auto-tty/pkg/openaiapi"
	"github.com/disksing/auto-tty/pkg/ptyterm"

	"github.com/rivo/tview"
)

// Run initializes and starts the application with the given config.
// configDir is the resolved config directory used to resolve relative log paths.
func Run(cfg config.App, configDir string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tvApp := tview.NewApplication()
	ptyCtrl := ptyterm.NewPtyControl(func() { go tvApp.QueueUpdateDraw(func() {}) })

	model := &appModel{
		appView: tvApp,
		pty:     ptyCtrl,
		ctx:     ctx,
		cancel:  cancel,
	}
	model.aiMode.Store(int32(runModeAIControl))

	model.setupUI()

	if err := ptyCtrl.StartShell(ctx, cfg.Terminal.Shell); err != nil {
		return fmt.Errorf("failed to start shell: %w", err)
	}

	// Resolve message log path relative to config dir; empty means disabled.
	var messageLogPath string
	if logFile := strings.TrimSpace(cfg.Logging.MessageLogFile); logFile != "" {
		if filepath.IsAbs(logFile) {
			messageLogPath = logFile
		} else {
			messageLogPath = filepath.Join(configDir, logFile)
		}
	}
	logger, err := openaiapi.NewMessageLogger(messageLogPath)
	if err != nil {
		return fmt.Errorf("log init error: %w", err)
	}
	defer logger.Close()

	aiClient, err := openaiapi.NewClientFromConfig(openaiapi.ClientConfig{
		APIKey:            cfg.OpenAI.APIKey,
		BaseURL:           cfg.OpenAI.BaseURL,
		Model:             cfg.OpenAI.Model,
		ContextTokenLimit: cfg.OpenAI.ContextTokenLimit,
		RequestHeaders:    cfg.OpenAI.RequestHeaders,
	}, logger)
	if err != nil {
		return fmt.Errorf("AI client init error: %w", err)
	}
	model.aiClient = aiClient
	model.aiClient.SetToolExecutor(model.executeToolActionSync)
	go model.readPTYLoop()
	go model.observeDispatchLoop()
	model.messages.SetInitial(fmt.Sprintf("[deepskyblue]%s[-]\n\n[yellow][system][-] Auto TTY: collaborate with AI in one shared terminal.\n", startupASCIIArt()))
	model.status.Render()

	if err := model.appView.SetRoot(model.layout(), true).EnableMouse(true).Run(); err != nil {
		return fmt.Errorf("ui error: %w", err)
	}

	model.shutdown()
	return nil
}
