# slac
Slack の DM かメンションを受けて、手元の `claude -p` に答えさせる1人用の Bot。使い方、守っていること、全体の流れは README.md（How to use、Safeguards、Limitations、How it works）にある。

## コマンド
- 変更したら `make check` を通す（gofmt、`go test -race`、golangci-lint）
- bot のインターフェース（`Poster`、`Stream`、`Asker`）を変えたら、`make generate` でテストの偽物（`internal/bot/mock_test.go`）を作り直す
- moq と golangci-lint は `go.tool.mod` で入れていて、`go tool -modfile=go.tool.mod <名前>` で動く

## 依存の向き
- `internal/bot` が中核で、`internal/slackio` も `internal/claude` も import しない。外とのやり取りは、bot が決めたインターフェース（`Poster`、`Stream`、`Asker`）を通す。bot を Slack や claude の起動の仕方から切り離しておくため
- `internal/slackio` と `internal/claude` は bot を import して、そのインターフェースを満たす。境界をまたぐ型（`bot.Message`、`bot.Question`、`bot.Task` など）は bot に置く
- slack-go を使うのは `internal/slackio`、`claude` を起動するのは `internal/claude`、環境変数の名前を知っているのは `internal/config` だけ。`main.go` は部品を作ってつなぐだけ
- usecase、repository のような層は足さない。役目ごとのパッケージのままにする

## 安全のために変えないこと
slac は、自分の PC の Claude Code を Slack から動かす。次の守りを弱める変更は、実装する前にユーザーに相談する。理由は README の Safeguards と Limitations にある。
- 起動の直後に `ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN`、Slack の2つのトークンを環境変数から消す（`main.go`）
- `claude -p` には、slac の設定（`internal/claude/settings.json`）を常に `--settings` で渡し、利用者が `SLAC_CLAUDE_ARGS` で上書きできないようにする（`internal/claude` の `reservedArgs`）
- `claude -p` では、Slack にメッセージを送るツールを常に拒否する（`internal/claude/settings.json` の deny。消すと `TestSettings` が落ちる）
- オーナー（`SLACK_OWNER_ID`）の投稿にだけ答え、Bot の投稿と編集した投稿には答えない（`internal/bot` の `ignored`）
- Socket Mode で PC から外へつなぐだけにし、外から受け付けるポートを作らない
- Bot の権限（スコープ）は `app_mentions:read`、`im:history`、`chat:write`、`reactions:write` の4つだけにする
- トークンはログに出さない

## 書き方
- コメント、doc、README は日本語で書く。何をするかに加えて、なぜそうするかを書く
- Go の宣言の置き場所は `.claude/rules/go-declarations.md`、テストの書き方は `.claude/rules/go-testing.md` に従う。ファイルを開く前に置き場所や書き方を決めるとき（設計の相談など）は、これらを直接読む
