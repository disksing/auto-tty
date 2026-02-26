package config

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
)

// DefaultConfigTemplate is written to config.toml when no config file exists.
const DefaultConfigTemplate = `[terminal]
# shell = "bash"

[openai]
api_key = "sk-xxxx"
base_url = "https://api.openai.com"
model = "gpt-4o-mini"
# context_token_limit = 32000

[openai.request_headers]
"HTTP-Referer" = "https://example.com"
"X-Title" = "auto-tty"

# Example: kimi-for-coding
# [openai]
# api_key = "sk-xxxx"
# base_url = "https://api.kimi.com/coding"
# model = "kimi-for-coding"
# context_token_limit = 262144
#
# [openai.request_headers]
# "User-agent" = "KimiCLI/1.8"

[logging]
# message_log_file = "messages.log"
`

// App stores runtime configuration loaded from toml.
type App struct {
	Terminal Terminal `toml:"terminal"`
	OpenAI   OpenAI   `toml:"openai"`
	Logging  Logging  `toml:"logging"`
}

type Terminal struct {
	Shell string `toml:"shell"`
}

type OpenAI struct {
	APIKey            string            `toml:"api_key"`
	BaseURL           string            `toml:"base_url"`
	Model             string            `toml:"model"`
	ContextTokenLimit int               `toml:"context_token_limit"`
	RequestHeaders    map[string]string `toml:"request_headers"`
}

type Logging struct {
	// MessageLogFile is the log filename relative to config dir.
	// Leave empty to disable message logging.
	MessageLogFile string `toml:"message_log_file"`
}

// Load reads and validates a config file.
func Load(path string) (App, error) {
	var cfg App
	if _, err := os.Stat(path); err != nil {
		return App{}, fmt.Errorf("config file not found: %s", path)
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return App{}, err
	}
	return cfg, nil
}
