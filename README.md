# niao-disco

Discord のテキストチャンネルを、手元の Codex セッションから扱う Bot。Go のプロセスが受信を続け、owner の依頼を SQLite に保存します。Codex は未処理の依頼を読んで作業し、CLI 経由で返信します。

## Discord 側の準備

1. [Developer Portal](https://discord.com/developers/applications) で作成済みのアプリを開き、**Bot → Privileged Gateway Intents → Message Content Intent** を有効にして保存します。通常のチャンネル投稿の本文を読むために使います。Members / Presence Intent は不要です。
2. **Installation → Guild Install** で scope に **bot** を選び、**View Channels / Send Messages / Read Message History** を付けます。Read Message History は元投稿への返信に必要です。インストールリンクからテスト用サーバーに追加し、対象チャンネルの権限上書きでもこの3つが有効か確認してください。新しい 👀 を付けるには **Add Reactions（リアクションの追加）** も有効にします。
3. **Bot** 画面で取得した **Bot Token** を下記のローカル設定に入れます。Application ID、Public Key、Client Secret は使いません。
4. Discord クライアントの **ユーザー設定 → 詳細設定 → 開発者モード** を有効にし、サーバー・対象テキストチャンネル・自分のユーザーのメニューからそれぞれ ID をコピーします。同じサーバーの複数のテキストチャンネルを監視できます。

[Discord Gateway Intents](https://docs.discord.com/developers/events/gateway#gateway-intents) · [Discord Create Message](https://docs.discord.com/developers/resources/message#create-message)

## ビルドと起動

Go 1.27.4、CGO と C コンパイラを使います。macOS で Homebrew の Go を使う場合、古い GOROOT が設定されていれば `unset GOROOT` して `go version` を確認してください。

```sh
go build -o niao-disco .
(umask 077 && cp -n .env.example .env && cp -n niao.example.toml niao.toml)
```

ローカルのエディタで `.env` に Bot Token を、`niao.toml` の `[discord]` にサーバー ID、チャンネル ID、owner のユーザー ID を文字列で記入してください。

`[discord]` の `channel_ids = ["チャンネルID1", "チャンネルID2"]` で監視先を指定します。省略時・空配列時は従来の `channel_id`（または `DISCORD_CHANNEL_ID`）を監視します。配列を指定した場合、従来のチャンネルも監視するにはその ID を含めます。RSS・GitHub・進捗報告の投稿先は引き続き `channel_id` です。変更は `./niao-disco local restart` で反映します。返信と会話履歴は元のチャンネルに限定し、trusted の上限は全監視チャンネルで合算します。

## ローカル設定

リポジトリ直下の `niao.toml` を自動で読み込みます。ひな形は [niao.example.toml](niao.example.toml) です。Bot Token は引き続き `.env` または環境変数の `DISCORD_BOT_TOKEN` に設定します。各設定の優先順位はシェルの環境変数、TOML、`.env` の順です。既存の `.env` のみの構成でも起動できます。

```toml
[sqlite]
warn_mib = 100
```

`./niao-disco local start --config /path/to/bot.toml` のように起動時にファイルを選べます。あとから手動で操作するときも同じファイルを指定します（例：`./niao-disco --config /path/to/bot.toml local restart`）。設定変更は restart で反映します。通知された Codex コマンドには選択したパスが引き継がれます。複数の設定を同時に運用する場合は、それぞれに別の `local.state_dir` を設定してください。相対パスは CLI の作業ディレクトリが基準です。既定の `niao.toml` は Git の管理対象外です。

## local mode の起動・停止

リポジトリ直下から、Discord の受信と Codex への通知をまとめて管理できます。

```sh
./niao-disco local start      # 初回は現在の CODEX_THREAD_ID を使う
./niao-disco local status     # listen / notify の稼働状態、保存済みの通知先、SQLite の論理サイズとファイル合計
./niao-disco local stop
./niao-disco local restart    # 同じ通知先で起動。停止状態からも使える
```

owner は Discord で「@niao 今のステータスは？」と聞いても、稼働状況と SQLite の容量を確認できます。ファイル合計には DB 本体・WAL・SHM を含みます。

通常のターミナルで初めて起動するときは `local start --thread UUID`、担当チャットを変更するときは `local restart --thread UUID` を使います。起動後はターミナルを閉じても動きます。ビルドや .env の変更後は restart で反映します。停止中も受信済みイベント・ack・通知先は状態ディレクトリ（既定は `.niao-disco`）に残ります。診断ログは同ディレクトリの `local.log` を確認してください。

個別の起動コマンド `listen` と `notify --thread UUID` も利用できます。個別起動からまとめて管理する方式に移る場合は、各端末で Ctrl-C してから `local start` を実行してください。個別起動の listener はイベントを標準出力へ JSONL で流します。

### macOS のスリープ・復帰通知

スリープ開始から4時間以上経って復帰すると、通常の復帰通知が届いた後に、担当の Codex セッションが考えた「今日の一言」を同じチャンネルに1件投稿します。IOKit・SleepWatcher の両方が対象です。開始時刻が不明な復帰や4時間未満の復帰では、通常の復帰通知だけを送ります。

実験的に、Niao 自身が IOKit でスリープ開始と復帰完了を監視できます。`niao.toml` の既存の `[local]` に次の設定を追加します。

```toml
[local]
iokit_power_monitor = true
```

macOS でビルドしたバイナリ（cgo 有効）を使い、`./niao-disco local start` を実行します。稼働中の Niao に設定を反映するときは `local restart` を使います。`local status` の `iokit_power_monitor=true` で登録を確認でき、`local stop` で監視も終了します。監視中は同じ状態ディレクトリの SleepWatcher フックが投稿を譲るため、切り替え時の二重通知を防げます。

内蔵監視は既定で無効です。従来の SleepWatcher 方式を使う場合は次の手順で設定します。

SleepWatcher のフックを登録すると、listener が稼働している間、Mac のスリープ開始と復帰を `discord.channel_id` に投稿します。リポジトリ直下でビルドしてから、一度だけ次を実行します。

```sh
brew install sleepwatcher
ln -s "$PWD/scripts/sleepwatcher-hook" ~/.sleep
ln -s "$PWD/scripts/sleepwatcher-hook" ~/.wakeup
brew services start sleepwatcher
```

既にフックがある場合は、既存スクリプトから `/path/to/niao-disco/scripts/sleepwatcher-hook sleep` または `wake` を呼び出してください。別の設定ファイルで起動している場合は、フックにも同じ `NIAO_CONFIG` を絶対パスで渡します。

イベント時刻を SQLite に記録し、スリープ直前は送信用に最大3秒待ちます。送信待ちの通知は復帰後も処理されます。Discord への接続に失敗した場合は再試行し、届いたか不明な場合は既存の outbox と同様に `uncertain` になります。監視サービスの確認は `brew services info sleepwatcher`、停止は `brew services stop sleepwatcher` です。

## Codex セッションで試す

このリポジトリを開いたローカルの Codex チャットで「`$niao-disco-local` でこのチャットを Bot の担当にして」と頼めます。[運用スキル](.agents/skills/niao-disco-local/SKILL.md) に起動・引き継ぎ・返信の手順があります。

通知プロセスは未処理の owner 投稿を見つけると `codex queue --resume` で指定セッションに固定文を登録します。対象セッションが通知を処理すると、受信箱から投稿を取り出して返信します。通知済みの ID は SQLite に保存され、再起動しても同じ投稿の通知を繰り返しません。Codex CLI がローカルの状態 DB を更新できる環境で実行してください。CLI が復帰エラーを報告した場合、通知は登録済みでもチャットを開いて再開する必要があることがあります。通常の承認は Codex で行います。

Discord から owner として `ping` を投稿し、元投稿への返信で `pong` が届けば一往復成功です。作業依頼は Bot 本人か、Bot に付いているロールにメンションしてください。たとえば `@Botロール ping` も `ping` として届きます。メンションを受信すると listener が 👀 を付けます。リアクションに失敗したら短い受領コメントを返します。監視はアクティブな Codex セッション1つを想定しています。セッション停止中も listener が動いていれば依頼は蓄積し、監視を再開すると古いものから読めます。

手動で同じ流れを確認する例です。ID は `next` が返す実際の `message_id` に置き換えてください。

```sh
./niao-disco next --wait 30s
printf '%s\n' pong | ./niao-disco send --reply-to MESSAGE_ID
./niao-disco ack MESSAGE_ID
```

`next` は未処理がなければ出力なしで正常終了します。ack までは同じ依頼を返すため、承認待ちの通知だけでは ack しません。受信重複は message ID で除去します。作業や返信の成功後、ack 前に止まった場合は、再実行する前に Discord の返信と作業結果を確認してください。listener の起動時、Discord への再接続時、スリープ復帰を検出したときは、各監視チャンネルの直近48時間の履歴から Bot 本人・Bot のロール宛ての未受信メンションを自動で拾い、通常の権限判定と返信処理に渡します。メンションなしの ping や挨拶は遡りません。最新の投稿から遡り、Bot の返信がある投稿や SQLite に受信済みの投稿を除外します。新規チャンネルでは監視開始後の投稿が対象です。履歴取得の失敗時は1分後に再試行します。

## 担当チャットに会話を引き継ぐ

`./niao-disco context --for MESSAGE_ID` は、`next` が返した owner 投稿を含め、その時点までの直近12発言を古い順の JSON 配列で返します。同じサーバー・チャンネル・owner の投稿と、それらへの Bot の返信が対象です。各要素は `message_id`、`role`（owner / bot）、`content`、返信の場合は `reply_to` を持ちます。Discord の返信先がこの範囲より古い場合も、保存済みなら返信先と、その Bot 返信が答えた元投稿を含めます。

新しい担当チャットも同じ状態ディレクトリでこのコマンドを使えます。参照だけでは ack されません。従来の受信履歴はそのまま利用でき、Bot の返信本文と Discord の返信関係は更新後から記録されます。送信後に履歴保存エラーが出た場合は Discord の元投稿で送達を確認してください。

返信元が履歴にない場合は `./niao-disco lookup MESSAGE_ID` で Discord の現在の投稿を直接読み、返信先を最大8件（起点を含む）までたどれます。指定チャンネルの子スレッドは Discord の「メッセージリンクをコピー」で得た URL を `./niao-disco lookup 'URL'` に渡すと、スレッドの元投稿も確認できます。本文、埋め込み、添付情報、転送スナップショットが対象です。Bot には対象チャンネルの閲覧・メッセージ履歴の読み取り権限と、対象スレッドへのアクセスが必要です。

## guest の応答

owner は Discord の送信者 ID で照合します。それ以外のユーザーの本文は owner の受信箱に入りません。guest の `ping` と挨拶は Go が直接返信します。その他の通常投稿は記録のみで、Bot 宛てのメンションにだけ雑談として応答します。

指定チャンネルで `!chat 今日の気分は？` と投稿すると、owner も guest もメンションなしで Ollama と雑談できます。owner の通常のメンションは引き続き Codex が担当します。

自由文の雑談を試す場合はローカルで Ollama を起動し、インストール済みのモデル名を TOML の `guest.model`（または `NIAO_GUEST_MODEL`）に設定して listener を再起動します。宛先は `127.0.0.1:11434/api/chat` 固定で、送る会話内容はその guest の今回の投稿だけです。ツール呼び出しはありません。モデル未設定なら対応できる挨拶と ping を案内します。[Ollama Chat API](https://docs.ollama.com/api/chat)

```sh
go test ./...
```

## SQLite の容量警告

TOML の `sqlite.warn_mib`（または `NIAO_DB_WARN_MIB`）に正の整数を設定し、local mode を再起動すると有効になります。未設定または空欄なら無効です。通知プロセスは起動時とその後1時間ごとに論理サイズを測定します。閾値を超えたときだけ担当の Codex チャットに実測値を渡し、Codex が通知文を作って設定済みチャンネルに投稿します。担当チャットの再開を待つ場合があります。

同じ超過が続く間は一度だけ投稿します。SQLite に状態を保持し、計測で閾値以下に戻ると次の超過で再通知します。通知文は `send-alert --id` の標準入力で渡します。送信中断などで送達が不明な場合は自動再送を抑止します。

## 外部プロセスからの投稿

Codex からの進捗報告は `$niao-disco-enqueue` で依頼できます。他のリポジトリでも使うには、この checkout のルートで次を一度実行します。

```sh
mkdir -p "${CODEX_HOME:-$HOME/.codex}/skills"
ln -s "$PWD/.agents/skills/niao-disco-enqueue" "${CODEX_HOME:-$HOME/.codex}/skills/niao-disco-enqueue"
```


設定した Discord チャンネルに投稿する本文を標準入力で渡します。

```sh
printf '%s\n' '新しい記事が公開されました https://example.org/posts/42' |
  ./niao-disco enqueue --source news --key article-42
```

コマンドが成功すると SQLite への登録が完了します。listener が停止中でも登録でき、次回起動すると未送信の投稿を処理します。生産側と listener には同じ設定ファイルと状態ディレクトリを指定してください。本文は空白のみを除く UTF-16 換算 2000 単位までで、メンション通知は無効です。

同じ宛先・source・key で再登録しても最初の本文を保持します。送信済みの行も重複判定に使います。送信結果は SQLite の `outbox` の `state` と `message_id` で確認できます。

レート制限時は指定の待ち時間後に再試行します。504 では保存済みの nonce で一度だけ再確認します。送達が不明な場合や送信中に listener が終了した場合は `uncertain`、権限不足などで拒否された場合は `failed` として保持します。これらの行は Discord 側と照合してから扱ってください。

`enqueue --source news` は Codex の要約を待ってから配信します。通知プロセスが担当チャットに依頼し、チャットが `gpt-6.2-sol`（推論強度 `xhigh`）のサブエージェントに記事の要約を依頼します。担当チャットが投稿文を `news-summary --id ID` に登録すると、送信ワーカーがその文を最初の Discord 投稿として送ります。要約が完了するまで原文はキューに保持されます。RSS watcher の `rss:購読名` も要約を待ちます。サブエージェントがリンク先を再取得し、記事本文に基づく日本語の概要を2〜3文で作成します。RSS の場合、担当チャットは概要だけを登録し、送信側がタイトル・概要・元URLをまとめます。本文が読めない場合は投稿を保留します。

## RSS / Atom の購読（niao-rss-watcher）

```sh
go build -o niao-disco .
go build -o niao-rss-watcher ./cmd/niao-rss-watcher
cp rss.example.toml rss.toml
```

`rss.toml` の `[[feeds]]` に安定した一意の `name` と実際のフィード `url` を指定します。複数購読するにはこのブロックを追加してください。初回の取得が成功すると掲載中の記事を既読にし、次の巡回で見つけた新着から Discord の送信キューに登録します。記事の識別には GUID / Atom ID、なければリンクを使います。

フィードごとに `notify_only = true` を指定すると、記事の要約を待たずにタイトルとリンクを通知します。指定しない場合は従来どおり記事の要約を待ちます。

```sh
./niao-rss-watcher run       # 1回だけ巡回
./niao-rss-watcher enable    # macOS で即時・定期実行を登録
./niao-rss-watcher status    # 設定配置・登録・無効化状態と前回の終了結果
./niao-rss-watcher disable   # 定期実行を停止。既読履歴は保持
```

設定パスは `run --config /path/to/rss.toml` や `enable --config /path/to/rss.toml` で指定できます。watcher は自身と同じディレクトリの `niao-disco enqueue` を購読設定のディレクトリで実行します。そこに listener と同じ `niao.toml` と必要な `.env` を置き、同じ outbox を使ってください。Discord へ配信するには outbox 対応版の listener を起動します。

LaunchAgent はログインユーザーごとに1件です。購読先は巡回ごとに読み直します。間隔（既定600秒）、設定パス、実行ファイルの場所を変えたときは `enable` を再実行してください。`status` の `installed` は plist の有無、`loaded` は登録状態、`disabled` は無効化指定です。巡回の合間はプロセスが終了していても登録中なら次回実行されます。既読データと診断ログは購読設定と同じディレクトリの `.niao-rss/` に保存します。

## GitHub の PR・Issue 通知

```sh
go build -o niao-disco .
go build -o github-poller ./cmd/github-poller
cp github-poller.example.toml github-poller.toml
```

`github-poller.toml` の `repos` に監視先を列挙します。

```toml
interval_seconds = 3600
repos = ["owner/repo-a", "owner/repo-b"]
```

- `./github-poller run` で1回巡回します。リポジトリを追加した初回は、その時点の最新項目を既読の基準として記録します。以降は作成日時で新着を取得し、その間に閉じた Issue やマージ済み PR も通知します。
- macOS の毎時巡回は `./github-poller enable`、確認は `status`、停止は `disable`。設定パスは各コマンドの `--config PATH` で変更できます。購読一覧は毎回読み直します。間隔変更後は再度 enable してください。
- 公開リポジトリは認証なしでも取得できます。非公開リポジトリや匿名 API のレート制限を避けたい場合は、対象リポジトリを読み取れるトークンを環境変数 `GITHUB_POLLER_TOKEN` または設定と同じディレクトリの `.env` に設定します。トークンはローカルに保管してください。
- 新着は1回の巡回でまとめて Discord に送り、設定済みの owner に1回メンションします。2000文字を超える場合は分割し、続きはメンションしません。公開・非公開にかかわらず、指定したリポジトリのタイトルとリンクが Bot の設定チャンネルに届きます。
- Bot と poller のバイナリは同じディレクトリに置きます。poller は設定ディレクトリから `niao-disco enqueue` を実行するので、listener と同じ送信先・状態ディレクトリを使うよう設定してください。巡回位置・配信待ちの報告と LaunchAgent のログは `.github-poller/` に保存します。

## owner と trusted の共有 Codex チャット

`niao.toml` の既存の `[discord]` に許可するユーザー ID を文字列で列挙し、`./niao-disco local restart` で反映します。

```toml
[discord]
trusted_user_ids = ["123456789012345678"]

[discord.trusted_mention_limits]
"123456789012345678" = 30
```

owner と trusted の依頼は同じ担当チャットの受信箱に到着順で届きます。`next` の `author_id`・`role`・`permission` がその依頼の送信者と許可範囲です。`reply_to` は発言者が参照した親、`respond_to_message_id` は Niao が返答する現在の投稿です。`send` と `ack` は受信箱の先頭の投稿を照合し、`context --for` はその発言者との履歴を返します。

owner は書き込みを含む通常の操作と承認フロー、trusted は個人情報を扱わない公開資料の読み取り・質問への回答を担当チャットに指示します。共有セッションのツール権限は共通であり、操作内容と回答に含める情報の判断は Codex が投稿ごとに行います。guest と明示的な `!chat` は従来どおりローカルの雑談経路です。

旧形式の `[discord.trusted]` はキーのユーザー ID を引き継ぎます。旧チャット UUID は通知先として使用しません。登録解除する場合は新旧両方の登録からその ID を削除してください。

trusted の Bot 宛て直接メンションと対象ロールへのメンションは、ユーザーごとに最初の1件の受信時刻から5時間で既定10件まで受け付けます。登録済みの trusted ユーザーは上の例のように ID ごとに正の整数で上限を指定できます。上限は枠の開始時に確定し、設定変更は再起動後に始まる枠から反映されます。最初に上限を超えた投稿には元の投稿への返信で上限と再開時刻を知らせます。同じ枠内のそれ以降のメンションは返信しません。超過分の本文は共有履歴に入れません。期限後の最初のメンションで新しい枠が始まります。枠は SQLite に保存し、再起動しても継続します。メンションを含まない発言はこの回数に含みません。

上限超過はその時間枠について担当 Codex チャットに一度通知します。異常な連投や攻撃的なプロンプトインジェクションなどから担当 Codex が危険を認めた場合、owner の事前確認を待たずに `./niao-disco local stop` で受信と通知を停止できます。停止理由は担当チャットに残し、owner が再開を指示するまで停止を維持します。
