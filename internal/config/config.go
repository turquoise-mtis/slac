// Package config は、slac の設定を環境変数（ふつうは source した .env）から読む。
// 環境変数の名前を知っているのは、このパッケージだけ。
package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sethvargo/go-envconfig/v2"
)

// Config は、slac の設定。
type Config struct {
	SlackAppToken string `env:"SLACK_APP_TOKEN, required"`
	SlackBotToken string `env:"SLACK_BOT_TOKEN, required"`
	OwnerID       string `env:"SLACK_OWNER_ID, required"` // 答える相手
	Reaction      string `env:"SLAC_REACTION, default=eyes"`
	// MaxConcurrency は、全体で同時に動かす claude の数の上限。
	MaxConcurrency int `env:"SLAC_MAX_CONCURRENCY, default=10"`

	Claude Claude
}

// Claude は、claude -p の動かし方の設定。どれも書かなければ既定の値になる。
type Claude struct {
	Timeout         time.Duration `env:"SLAC_CLAUDE_TIMEOUT, default=10m"` // claude 1回の上限
	Args            []string      `env:"SLAC_CLAUDE_ARGS"`                 // claude に足す引数（-p などは書けない）
	DisallowedTools []string      `env:"SLAC_DISALLOWED_TOOLS"`            // Slack の送るツールに足して拒否するツール
}

// Load は、環境変数から設定を読む。
func Load(ctx context.Context) (Config, error) {
	return load(ctx, envconfig.OsLookuper())
}

// load は、l から設定を読む。テストでは MapLookuper を渡し、テストを動かすシェルの環境変数に左右されないようにする。
func load(ctx context.Context, l envconfig.Lookuper) (Config, error) {
	var cfg Config
	if err := envconfig.ProcessWith(ctx, &envconfig.Config{Target: &cfg, Lookuper: l}); err != nil {
		return Config{}, err
	}
	for _, v := range []struct{ name, value string }{
		{"SLACK_APP_TOKEN", cfg.SlackAppToken},
		{"SLACK_BOT_TOKEN", cfg.SlackBotToken},
		{"SLACK_OWNER_ID", cfg.OwnerID},
	} {
		if v.value == "" {
			return Config{}, fmt.Errorf("%s is empty", v.name)
		}
	}
	cfg.Reaction = strings.Trim(cfg.Reaction, ":") // Slack の API は、コロンを付けない名前で受け取る
	if cfg.Reaction == "" {
		cfg.Reaction = "eyes"
	}
	if cfg.MaxConcurrency <= 0 {
		return Config{}, errors.New("SLAC_MAX_CONCURRENCY must be positive")
	}
	if cfg.Claude.Timeout <= 0 {
		return Config{}, errors.New("SLAC_CLAUDE_TIMEOUT must be positive")
	}
	return cfg, nil
}
