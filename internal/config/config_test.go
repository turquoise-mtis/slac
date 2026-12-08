package config

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/sethvargo/go-envconfig/v2"
)

// required は、必須の3つの環境変数。
var required = map[string]string{"SLACK_APP_TOKEN": "xapp-1", "SLACK_BOT_TOKEN": "xoxb-1", "SLACK_OWNER_ID": "U1"}

// env は、必須の3つに extra を重ねた環境変数を返す。extra の値が nil なら、その環境変数をなくす。
// 本物の環境変数ではなく MapLookuper から読むので、テストを動かすシェルの環境変数には左右されない。
func env(extra map[string]*string) envconfig.Lookuper {
	m := maps.Clone(required)
	for k, v := range extra {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = *v
		}
	}
	return envconfig.MapLookuper(m)
}

func TestLoad(t *testing.T) {
	t.Run("必須の3つだけなら、リアクション、同時に動かす数、claude の設定は既定の値になる", func(t *testing.T) {
		cfg, err := load(t.Context(), env(nil))

		if err != nil {
			t.Fatal(err)
		}
		want := Config{
			SlackAppToken: "xapp-1", SlackBotToken: "xoxb-1", OwnerID: "U1", Reaction: "eyes", MaxConcurrency: 10,
			Claude: Claude{Timeout: 10 * time.Minute},
		}
		if diff := cmp.Diff(want, cfg); diff != "" {
			t.Errorf("設定 (-want +got):\n%s", diff)
		}
	})

	t.Run("SLAC_ の環境変数で、claude の上限、足す引数、拒否するツールを変えられる", func(t *testing.T) {
		cfg, err := load(t.Context(), env(map[string]*string{
			"SLAC_CLAUDE_TIMEOUT":   new("90s"),
			"SLAC_CLAUDE_ARGS":      new("--model,opus"),
			"SLAC_DISALLOWED_TOOLS": new("Bash,Edit"),
		}))

		if err != nil {
			t.Fatal(err)
		}
		want := Claude{Timeout: 90 * time.Second, Args: []string{"--model", "opus"}, DisallowedTools: []string{"Bash", "Edit"}}
		if diff := cmp.Diff(want, cfg.Claude); diff != "" {
			t.Errorf("claude の設定 (-want +got):\n%s", diff)
		}
	})

	t.Run("SLAC_REACTION で、受け付けた投稿に付けるリアクションを変えられる。コロンで囲んでもよい", func(t *testing.T) {
		for _, v := range []string{"hourglass", ":hourglass:"} {
			cfg, err := load(t.Context(), env(map[string]*string{"SLAC_REACTION": new(v)}))

			if err != nil || cfg.Reaction != "hourglass" {
				t.Errorf("SLAC_REACTION=%s: (%q, %v), want hourglass", v, cfg.Reaction, err)
			}
		}
	})

	t.Run("SLAC_REACTION が空なら（コロンだけでも）、既定の eyes にする", func(t *testing.T) {
		for _, v := range []string{"", "::"} {
			cfg, err := load(t.Context(), env(map[string]*string{"SLAC_REACTION": new(v)}))

			if err != nil || cfg.Reaction != "eyes" {
				t.Errorf("SLAC_REACTION=%q: (%q, %v), want eyes", v, cfg.Reaction, err)
			}
		}
	})

	t.Run("SLAC_MAX_CONCURRENCY で、同時に動かす claude の数を変えられる", func(t *testing.T) {
		cfg, err := load(t.Context(), env(map[string]*string{"SLAC_MAX_CONCURRENCY": new("1")}))

		if err != nil || cfg.MaxConcurrency != 1 {
			t.Errorf("SLAC_MAX_CONCURRENCY=1: (%d, %v), want 1", cfg.MaxConcurrency, err)
		}
	})

	t.Run("SLAC_MAX_CONCURRENCY が0以下なら、エラーにする", func(t *testing.T) {
		for _, v := range []string{"0", "-1"} {
			_, err := load(t.Context(), env(map[string]*string{"SLAC_MAX_CONCURRENCY": new(v)}))

			if err == nil || err.Error() != "SLAC_MAX_CONCURRENCY must be positive" {
				t.Errorf("SLAC_MAX_CONCURRENCY=%s: err = %v, want SLAC_MAX_CONCURRENCY must be positive", v, err)
			}
		}
	})

	t.Run("必須の環境変数がなければ、その名前を挙げてエラーにする", func(t *testing.T) {
		_, err := load(t.Context(), env(map[string]*string{"SLACK_OWNER_ID": nil}))

		if err == nil || !strings.Contains(err.Error(), "SLACK_OWNER_ID") {
			t.Errorf("err = %v, want SLACK_OWNER_ID を挙げたエラー", err)
		}
	})

	t.Run("必須の環境変数が空なら、エラーにする（.env.example の「export SLACK_OWNER_ID=」のまま source したとき）", func(t *testing.T) {
		for key := range required {
			_, err := load(t.Context(), env(map[string]*string{key: new("")}))

			if want := key + " is empty"; err == nil || err.Error() != want {
				t.Errorf("%s が空: err = %v, want %s", key, err, want)
			}
		}
	})

	t.Run("上限が時間として読めなければ、エラーにする", func(t *testing.T) {
		_, err := load(t.Context(), env(map[string]*string{"SLAC_CLAUDE_TIMEOUT": new("abc")}))

		// 環境変数の名前ではなく、項目の名前（Timeout）で出る
		if err == nil || !strings.Contains(err.Error(), `Timeout: time: invalid duration "abc"`) {
			t.Errorf("err = %v, want 時間として読めないエラー", err)
		}
	})

	t.Run("上限が0なら、エラーにする", func(t *testing.T) {
		_, err := load(t.Context(), env(map[string]*string{"SLAC_CLAUDE_TIMEOUT": new("0s")}))

		if err == nil || err.Error() != "SLAC_CLAUDE_TIMEOUT must be positive" {
			t.Errorf("err = %v, want SLAC_CLAUDE_TIMEOUT must be positive", err)
		}
	})
}
