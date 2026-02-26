package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/disksing/auto-tty/pkg/app"
	"github.com/disksing/auto-tty/pkg/config"
)

func main() {
	var configDir string
	flag.StringVar(&configDir, "c", "", "config directory (default: ~/.auto-tty)")
	flag.Parse()

	// Resolve config directory.
	if strings.TrimSpace(configDir) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: cannot determine home directory: %v\n", err)
			os.Exit(1)
		}
		configDir = filepath.Join(home, ".auto-tty")
	}
	// Expand leading ~ manually in case the user typed it explicitly.
	if strings.HasPrefix(configDir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: cannot determine home directory: %v\n", err)
			os.Exit(1)
		}
		configDir = filepath.Join(home, configDir[2:])
	}
	configDir = filepath.Clean(configDir)

	configPath := filepath.Join(configDir, "config.toml")

	// If config file does not exist, create config directory + default config, then exit.
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		if mkErr := os.MkdirAll(configDir, 0o755); mkErr != nil {
			fmt.Fprintf(os.Stderr, "error: failed to create config directory %s: %v\n", configDir, mkErr)
			os.Exit(1)
		}
		if writeErr := os.WriteFile(configPath, []byte(config.DefaultConfigTemplate), 0o644); writeErr != nil {
			fmt.Fprintf(os.Stderr, "error: failed to write config file %s: %v\n", configPath, writeErr)
			os.Exit(1)
		}
		fmt.Printf("Config file created: %s\n", configPath)
		fmt.Println("Please edit the file and set your OpenAI API key, then run auto-tty again.")
		os.Exit(0)
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}

	if err := app.Run(cfg, configDir); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
