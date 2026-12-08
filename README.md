# slac

[![CI](https://github.com/turquoise-mtis/slac/actions/workflows/ci.yml/badge.svg)](https://github.com/turquoise-mtis/slac/actions/workflows/ci.yml)
[![codecov](https://codecov.io/gh/turquoise-mtis/slac/branch/main/graph/badge.svg)](https://codecov.io/gh/turquoise-mtis/slac)
[![Go](https://img.shields.io/github/go-mod/go-version/turquoise-mtis/slac)](go.mod)
[![License](https://img.shields.io/github/license/turquoise-mtis/slac)](LICENSE)

Slack の DM かメンションで質問すると、手元の claude -p（Claude Code を対話なしで1回動かすモード）が答え、回答をスレッドに返す1人用の Bot です。PC から Slack へつなぐので、公開の URL は要りません。

- 答えるのは、SLACK_OWNER_ID に書いた1人（オーナー）の質問だけです。自分のサブスクで、他人の質問に答えさせないでください。
- claude は Bot を起動したディレクトリで、ふだんのターミナルの Claude Code と同じ設定に、slac の設定（[internal/claude/settings.json](internal/claude/settings.json)）を --settings で足して動きます。
  - slac の設定は、bypass で動かさない、deny（秘密のファイル、危ないコマンド、Slack の送るツール）、サンドボックスをオンにする、の3つです。
  - それ以外（allow、サンドボックスの allowedDomains・allowRead・allowWrite、MCP など）は、ふだんの設定がそのまま効きます。
  - 権限のモードは auto を想定しています。~/.claude/settings.json の permissions.defaultMode を auto にするか、SLAC_CLAUDE_ARGS に --permission-mode,auto を書いてください（claude -p は、モードを決めていないと Manual で始まります）。
- slac の deny で止めるのは、よくある秘密のファイル（~/.ssh、~/.aws、.env など）だけです。ほかに読ませたくない場所は、ふだんの permissions.deny に Read(~/secrets/**) のように、Bash からも読ませないなら sandbox.filesystem.denyRead にも書いておいてください。
- ~/.claude の設定と、起動したディレクトリの CLAUDE.md や .claude/settings.json（フック、env、apiKeyHelper）はそのまま効き、フックのコマンドは信頼の確認なしに走ります（claude -p は信頼の確認を出しません）。
- そのため、自分で書いたリポジトリなど、信頼できる所でだけ起動してください。使う前に [Limitations](#limitations) も読んでください。

## Setup

前提：

- Claude Code（claude コマンド）に、サブスクのアカウントでログインしていること
- Go 1.27.1 以上
- Slack App を作ってインストールできるワークスペース

1. リポジトリを clone します。

   ```sh
   git clone https://github.com/turquoise-mtis/slac.git && cd slac
   ```

2. claude.ai の Settings の Usage で、usage credits（追加課金）をオフにしておきます。
3. api.slack.com/apps で Create New App → From a manifest を選び、JSON のタブに docs/slackapp/slack-manifest.json5 を貼って作ります（先頭の // の行は除きます）。
4. Basic Information の App-Level Tokens で、connections:write を付けたトークン（xapp-）を作ります。
5. Install App でワークスペースに入れ、Bot User OAuth Token（xoxb-）を控えます。
6. Slack で自分のプロフィールを開き、メニューの「メンバー ID をコピー」で自分の ID（U…）を控えます。
7. .env.example を .env に写し、4〜6で控えた3つ（SLACK_APP_TOKEN、SLACK_BOT_TOKEN、SLACK_OWNER_ID）を書きます（.env は .gitignore 済み）。どれかが空か、SLACK_OWNER_ID が Bot 自身の ID なら起動しません。ほかの設定は [Configuration](#configuration) を見てください。

   ```sh
   cp .env.example .env   # 写してから、エディタで3つの値を書く
   ```

8. go install で入れ、質問したいリポジトリのディレクトリで起動します。slac は Go のインストール先（GOBIN、なければ $(go env GOPATH)/bin）に入るので、そこを PATH に入れておきます。claude も PATH から探します。

   ```sh
   go install .
   cd ~/src/my-repo && (source /path/to/slac/.env && slac)
   ```

   Bot に DM して回答が返れば、動いています（「起動しました」のログや :eyes: は claude に聞く前に出るので、それだけでは分かりません）。起動するのは1つだけにします（2つ動かすと、イベントがどちらか片方に届き、会話の続きが切れます）。

slac 自身で試すなら、slac のディレクトリで (source .env && go run .) でも動きます。このディレクトリには .env があるので、permissions.deny と sandbox.filesystem.denyRead で .env を読めないようにしておくか、試すのは DM だけにしてください。

## How to use

- DM なら slac の Messages タブから、チャンネルなら Bot を招待して @slac を付けて質問します。
- 受け付けると :eyes:（SLAC_REACTION で変えられます）が付き、スレッドに作業中の印（slac is working）が出ます。claude がツールを使うと、スレッドの回答のメッセージに、使ったツールがカードで並びます。カードに出るのは、ツールの名前と、Bash の説明（claude が付ける description）、Read・Edit・Write のファイルのパス（起動したディレクトリの下はそこから、ホームの下は ~/ から）だけで、コマンドやファイルの中身は出ません。6回目からは「Other tools (N)」の1枚にまとまり、開くと使ったツールが並びます。終わると、その下に回答が出て、:eyes: は外れます。ツールを使わなかったときは、回答だけが出ます。
- 別のスレッドの質問は、前の回答を待たずに同時に答えます（既定で10個まで。SLAC_MAX_CONCURRENCY で変えられます）。同じスレッドの続きは、前の回答が出てから、送った順に答えます。順番を待っている間は :eyes: だけが付き、作業中の印とカードは claude が動き始めてから出ます。
- 続きは同じスレッドに送ります（チャンネルのスレッドでは毎回 @slac を付けます）。新しい話題はスレッドの外に送ります。
- 上限（既定は10分）までに終わらない質問は止めて、エラーを返します。同じスレッドに返信すれば、止めたところから続けられます。11,000字を超える回答は末尾を切り、「(truncated because it was too long)」と付けて投稿します。投稿に失敗したときは「Error: could not post the answer (理由)」が出ます。
- DM しても :eyes: が付かず、回答も出ないときは、起動時のログの owner_id が自分のメンバー ID かを確かめます。同じスレッドでエラーが続くなら、スレッドの外で聞き直します。
- 止めるときは Ctrl+C を押します。答えている途中の claude を止め、その回答に「Error: stopped because slac was shut down. Reply in this thread to continue.」と書いてから終わります（もう一度 Ctrl+C を押すと、待たずに終わります）。順番を待っている質問には何も返さず、:eyes: が付いたまま残ります。起動し直しても、スレッドに返信すれば続きとして答えます。

## Configuration

設定はすべて環境変数で渡します。ふつうは .env に書いて、起動の前に source します（.env.example に一覧があります）。

| 環境変数 | 必須 | 既定 | 中身 |
|---|---|---|---|
| SLACK_APP_TOKEN | ○ | | App-Level Token（xapp-） |
| SLACK_BOT_TOKEN | ○ | | Bot User OAuth Token（xoxb-） |
| SLACK_OWNER_ID | ○ | | 答える相手のメンバー ID（U…） |
| SLAC_REACTION | | eyes | 受け付けた投稿に付けるリアクションの絵文字の名前（hourglass など）。:eyes: のようにコロンで囲んでもよい |
| SLAC_MAX_CONCURRENCY | | 10 | 全体で同時に動かす claude の数。1 なら1つずつ答える。同じスレッドの質問は、これに関係なく1つずつ、送った順に答える |
| SLAC_CLAUDE_TIMEOUT | | 10m | claude 1回の上限。15m、90s のように書く |
| SLAC_CLAUDE_ARGS | | なし | claude に足す引数をカンマ区切りで（例：--model,opus）。slac が付ける -p、--output-format、--input-format、--disallowedTools、--permission-prompts、--settings、--append-system-prompt、--resume、--session-id など、会話の扱いを変える --continue、--fork-session、--no-session-persistence を書くと起動しない |
| SLAC_DISALLOWED_TOOLS | | なし | 拒否するツールをカンマ区切りで。Slack コネクタの送るツールは、書かなくても常に拒否する |

一覧はカンマで区切るので、カンマを含む値（長い文など）は SLAC_CLAUDE_ARGS では渡せません。

## Safeguards

| 対策 | 目的 | 場所 |
|---|---|---|
| オーナーにだけ答える | 他人にサブスクを使わせない。Bot 自身の回答や編集の通知に反応しない | internal/slackio の toMessage、internal/bot の ignored |
| slac の設定を --settings で渡す（bypass で動かさない、deny を足す、サンドボックスをオンにする） | 利用者のふだんの設定が緩くても、Slack から頼まれた作業を、これより緩い設定で動かさない | internal/claude/settings.json、internal/claude の Ask |
| Slack コネクタの送るツールを使わせない（settings.json の deny） | Slack コネクタを通って Bot が自分を呼ぶループを防ぐ | internal/claude/settings.json |
| 確認が要る操作は、待たずに拒否する（--permission-prompts none） | 答える人のいない確認で、時間切れまで止まらないようにする（それ以外はモードが決める） | internal/claude の Ask |
| API キーと Slack のトークンを claude に渡さない | シェルから引き継いだ ANTHROPIC_API_KEY と ANTHROPIC_AUTH_TOKEN で、意図せず従量課金にしない。SLACK_APP_TOKEN と SLACK_BOT_TOKEN を、claude とフックの環境変数に残さない | main.go の main |

Slack コネクタの送るツールを使わせないのは、ループを防ぐためです。claude がコネクタでスレッドや Bot に投稿すると、その投稿はオーナー本人の名前で出るので照合を通り、Bot がまた答えてしまいます。拒否するのは claude.ai の Slack コネクタの slack_send_message と slack_schedule_message、slack_complete_file_upload（ファイルをスレッドに共有すると、添えたコメントが本人の投稿として出る）だけで、Slack の検索や読み取りなど、ほかの MCP のツールはふだんどおり使えます。

## Limitations

| しないこと | 起きうること |
|---|---|
| 回答の中身の確認 | 回答に <!here> や <!channel> が入ると、チャンネルの全員に通知が飛びうる。claude が読んだ .env などの秘密も、そのまま投稿する |
| 読み書きと実行の制限 | deny やサンドボックスで止めていない操作は、モード（auto など）が許せば行われる。起動したディレクトリの外のファイルも読みうる。Slack に出るのはツールの名前と、Bash の説明、ファイルのパスだけで、書き換えやコマンドの中身は見えないので、頼んだ後は git status などで確かめる。Bash の説明は claude が書く文で、実際のコマンドと合っているとは限らない |
| Bot 専用の claude の設定 | slac が足すのは settings.json の締める設定だけで、~/.claude と、起動したディレクトリの CLAUDE.md、.claude/settings.json、.mcp.json はそのまま効く。フックのコマンドは信頼の確認なしに走り、.mcp.json の MCP サーバーも確認なしにつながる。 |
| サンドボックスなしで動かす | slac の設定でサンドボックスをオンにし、始められなければ claude を動かさない（failIfUnavailable）。サンドボックスを使えない環境では、質問に答えられない |
| ログインや版の事前の確認 | ログイン切れは、質問して初めて「Error:」で分かる。claude の版が変わってフラグが効かなくなっても、気づかない |
| 追加課金の停止 | usage credits がオンだと、上限の後は追加課金になりうる |
| 途中経過をすべて出す | ツールのカードは1つの回答に6枚まで（6枚目は「Other tools (N)」で、開くと最初の30回分が並ぶ）。カードの見出しは100字で切る。カードを出し始めてから10分を過ぎると、Slack がメッセージを打ち切るので、回答はふつうの投稿で出る。「Other tools」の行が多く、回答がとても長いときも、Slack がカードの下に足すのを断るので、回答はふつうの投稿で出る |
| 同時に動く claude どうしの調整 | 別のスレッドの claude は、同じディレクトリで同時に動く。同じファイルを書き換えたり、同じリポジトリで git を操作したりすると、ぶつかって片方の変更が消えうる。同時に動かすほど、プランの使用量の上限に早く当たり、途中経過の書き足しの間が空く（Slack の回数の上限に収めるため） |
| 会話の保存と常駐 | スレッドの続きを答えられるのは、claude が会話の記録を残している間だけ（cleanupPeriodDays、既定は30日）。消えた後の返信は、新しい会話として答える。ターミナルで動かすと、ターミナルを閉じたときに止まる（常駐は launchd で）。PC がスリープしている間は答えない |

## How it works

```
起動（main.go）
  config.Load で設定を読む → slackio.New → AuthTest（auth.test、Web API）で Bot 自身の ID を取る
  → claude.New → bot.New → slackio の Run が Slack へ WebSocket をつなぐ（切れたら張り直す）

Slack ──(WebSocket)────▶ slackio の receive
                           すぐ ack を返す → toMessage で DM とメンションを bot.Message にする
                           → 一度受けた投稿（channel と ts が同じ）がまた届いたら捨てる → bot.Handle（受け取った順に呼ぶ）
                         bot の Handle（すぐ戻る）
                           捨てる判定（オーナー以外、編集したメンション、空の質問）
                           → :eyes:（Poster.React、別の goroutine で）→ スレッドの列に積む（そのスレッドの worker がいなければ始める）
                         bot のスレッドごとの worker（列の質問を1つずつ、届いた順に）
                           全体の枠（SLAC_MAX_CONCURRENCY）が空くのを待つ → スレッドから session ID を決める → 作業中の印（Poster.SetStatus）
                           → システムプロンプトを組み立てる
                         claude の Ask（bot から見ると Asker）
                           claude -p --output-format stream-json --verbose --settings（slac の設定）（新しいスレッドなら --session-id、続きなら --resume。続きの会話がなければ --session-id で始め直す）、質問は stdin、上限で止める
                           出力のイベントを順に読み、ツールの始めと終わりを bot に知らせる（ツールの入力は、Bash の description と、Read・Edit・Write の file_path だけを読む）
                           システムプロンプトは --append-system-prompt で渡す
                         bot の progress（ツールを使ったときだけ）
                           最初のツールで回答のメッセージを始め（Poster.StartStream、chat.startStream）、2秒に1回、タスクを書き足す（chat.appendStream。全体で0.7秒に1回までに抑える）
                         bot の worker
                           ツールを使ったなら、タスクの下に回答を足して確定する（chat.appendStream、chat.stopStream）
                           ツールを使わなかったとき、メッセージに書けなかったときは Poster.Post（slackio が markdown_text で投稿、Web API）
                           作業中の印を消す → :eyes: を外す（Poster.Unreact）→ 列の次の質問へ（列が空なら worker は終わる）

止める（Ctrl+C、launchd の SIGTERM）
  ctx が切れる → 動いている claude に SIGINT を送る → 止めたことを回答に書いて確定し、:eyes: を外す（Slack には切れていない ctx で書く）
  → 順番を待っている質問は始めない（:eyes: は残る）→ 受け付けた質問がすべて片付いたら終わる
```

| パッケージ | 役目 |
|---|---|
| main.go | 設定を読み、部品を作ってつなぐだけ |
| internal/config | 設定（環境変数の名前を知っているのはここだけ） |
| internal/slackio | Slack を呼ぶ唯一の場所（接続、受信と変換、投稿、リアクション、作業中の印、回答のストリーミング）。回数の上限に当たらないよう、chat.appendStream は全体で0.7秒に1回までに抑え、Slack が 429（Too Many Requests）を返したら、Retry-After の秒数だけ待って1回だけ送り直す |
| internal/claude | claude -p を起動する唯一の場所（引数、slac の設定の settings.json、実行、stream-json の読み取り） |
| internal/bot | 中核（捨てる判定、スレッドと会話の対応、スレッドごとの列と同時に動かす数の上限、途中経過のタスク、システムプロンプト）。Slack も claude も知らず、Poster と Asker だけを見る |

システムプロンプト（internal/bot/system-prompt.md）で、Slack のスレッドで答えていること、回答の形（結論を1行目に、長さの目安など）、Slack に送るツールは使えないことを claude に伝えます。あわせて、今のスレッドの channel と thread_ts を伝えるので、claude は Slack の読み取りのツールで、スレッドの前の流れやほかの人の発言を読めます。

- Socket Mode：Bot の側から Slack へ WebSocket をつなぎ、イベントを受け取るしくみ。受け取りと ack はこの接続、:eyes: と投稿は Web API で行う
- ack：受け取ったことをすぐ知らせる応答（遅れると Slack が同じイベントを再送する）
- ts：投稿の ID（スレッドの最初の投稿の ts がスレッドの ID）
- markdown_text：Markdown のまま投稿する欄

## Development

開発のコマンド（make check、make lint-fix など）は、make help で見られます。

## Run in the background (launchd)

macOS では、launchd の LaunchAgent として常駐させられます。Mac にログインしている間は動き続け、ログインすると自動で起動します。

1. 自分の値を local.mk に書きます（.gitignore 済み）。WORKDIR は質問したいディレクトリ、ENV_FILE は3つの環境変数を書いたファイルです。

   ```make
   WORKDIR = $(HOME)/src
   ENV_FILE = $(HOME)/.config/slac.env
   ```

2. 起動用のスクリプト（~/bin/slac-launchd）と plist（~/Library/LaunchAgents/local.slac.plist）を置き、登録します。

   ```sh
   make launchd-install   # slac をビルドし、docs/launchd の雛形からスクリプトと plist を作って置く
   make start             # launchd に登録して起動する
   make status            # state = running なら動いている
   ```

| したいこと | コマンド |
|---|---|
| slac を直した後に入れ直す | make restart（ビルドして起動し直す） |
| ログを見る / 空にする | make logs / make clear-logs（ログは ~/Library/Logs/slac.log） |
| 常駐をやめる | make stop（plist は残る。また始めるなら make start） |
| 全部消す | make launchd-uninstall（launchd から外し、plist、起動用のスクリプト、slac、ログを消す。local.mk と ENV_FILE は残る） |

- 起動用のスクリプトは zsh -l で動くので、~/.zprofile の PATH が使えます（launchd は、シェルの設定を読まずに起動するため）。ENV_FILE は、このスクリプトの中でだけ読み、ほかのシェルには入れません。
- make stop と make restart でも、答えている途中の claude を止め、止めたことをスレッドに書いてから終わります。plist の ExitTimeOut で、止め始めてから60秒までは待ちます（それを過ぎると launchd が強制的に止めます）。
- 設定の誤り（環境変数が空、トークンが無効など）では、slac は終了コード0で終わり、launchd は起動し直しません。直したら make restart します。ネットワークの失敗では1で終わり、60秒後に起動し直します。
- 常駐している間は、ターミナルで slac を起動しないでください（2つ動くと、会話の続きが切れます）。
- WORKDIR が ~/Documents の下だと、macOS のプライバシーの設定で読めないことがあります。回答に Operation not permitted が出たら、システム設定の「プライバシーとセキュリティ」で許可します。
- PC がスリープしている間は答えません。電源につないでいる間はスリープしない設定にしておくと、離れていても答えられます。


## License

[MIT License](LICENSE)
