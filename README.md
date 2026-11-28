# niao-disco

Discord のテキストチャンネルを、手元の Codex セッションから扱う Bot。Go のプロセスが受信を続け、owner の依頼を SQLite に保存します。Codex は未処理の依頼を読んで作業し、CLI 経由で返信します。

## Discord 側の準備

1. [Developer Portal](https://discord.com/developers/applications) で作成済みのアプリを開き、**Bot → Privileged Gateway Intents → Message Content Intent** を有効にして保存します。通常のチャンネル投稿の本文を読むために使います。Members / Presence Intent は不要です。
2. **Installation → Guild Install** で scope に **bot** を選び、**View Channels / Send Messages / Read Message History** を付けます。Read Message History は元投稿への返信に必要です。インストールリンクからテスト用サーバーに追加し、対象チャンネルの権限上書きでもこの3つが有効か確認してください。新しい 👀 を付けるには **Add Reactions（リアクションの追加）** も有効にします。
3. **Bot** 画面で取得した **Bot Token** を下記のローカル設定に入れます。Application ID、Public Key、Client Secret は使いません。
4. Discord クライアントの **ユーザー設定 → 詳細設定 → 開発者モード** を有効にし、サーバー・対象テキストチャンネル・自分のユーザーのメニューからそれぞれ ID をコピーします。初版の対象は通常のテキストチャンネル1つです。

[Discord Gateway Intents](https://docs.discord.com/developers/events/gateway#gateway-intents) · [Discord Create Message](https://docs.discord.com/developers/resources/message#create-message)

## ビルドと起動

Go 1.27.4、CGO と C コンパイラを使います。macOS で Homebrew の Go を使う場合、古い GOROOT が設定されていれば `unset GOROOT` して `go version` を確認してください。

```sh
go build -o niao-disco .
(umask 077 && cp -n .env.example .env)
```

ローカルのエディタで `.env` に Bot Token、サーバー ID、チャンネル ID、owner のユーザー ID を記入してください。CLI はカレントディレクトリの `.env` を読みます。シェルに設定済みの環境変数が優先されます。

## local mode の起動・停止

リポジトリ直下から、Discord の受信と Codex への通知をまとめて管理できます。

```sh
./niao-disco local start      # 初回は現在の CODEX_THREAD_ID を使う
./niao-disco local status     # listen / notify の稼働状態と保存済みの通知先
./niao-disco local stop
./niao-disco local restart    # 同じ通知先で起動。停止状態からも使える
```

通常のターミナルで初めて起動するときは `local start --thread UUID`、担当チャットを変更するときは `local restart --thread UUID` を使います。起動後はターミナルを閉じても動きます。ビルドや .env の変更後は restart で反映します。停止中も受信済みイベント・ack・通知先は状態ディレクトリ（既定は `.niao-disco`）に残ります。診断ログは同ディレクトリの `local.log` を確認してください。

個別の起動コマンド `listen` と `notify --thread UUID` も利用できます。個別起動からまとめて管理する方式に移る場合は、各端末で Ctrl-C してから `local start` を実行してください。個別起動の listener はイベントを標準出力へ JSONL で流します。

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

`next` は未処理がなければ出力なしで正常終了します。ack までは同じ依頼を返すため、承認待ちの通知だけでは ack しません。受信重複は message ID で除去します。作業や返信の成功後、ack 前に止まった場合は、再実行する前に Discord の返信と作業結果を確認してください。listener 自体の停止中の投稿は履歴から取り込みません。

## 担当チャットに会話を引き継ぐ

`./niao-disco context --for MESSAGE_ID` は、`next` が返した owner 投稿を含め、その時点までの直近12発言を古い順の JSON 配列で返します。同じサーバー・チャンネル・owner の投稿と、それらへの Bot の返信が対象です。各要素は `message_id`、`role`（owner / bot）、`content`、返信の場合は `reply_to` を持ちます。Discord の返信先がこの範囲より古い場合も、保存済みなら返信先と、その Bot 返信が答えた元投稿を含めます。

新しい担当チャットも同じ状態ディレクトリでこのコマンドを使えます。参照だけでは ack されません。従来の受信履歴はそのまま利用でき、Bot の返信本文と Discord の返信関係は更新後から記録されます。送信後に履歴保存エラーが出た場合は Discord の元投稿で送達を確認してください。

## guest の応答

owner は Discord の送信者 ID で照合します。それ以外のユーザーの本文は owner の受信箱に入りません。guest の `ping` と挨拶は Go が直接返信します。その他の通常投稿は記録のみで、Bot 宛てのメンションにだけ雑談として応答します。

自由文の雑談を試す場合はローカルで Ollama を起動し、インストール済みのモデル名を `NIAO_GUEST_MODEL` に設定して listener を再起動します。宛先は `127.0.0.1:11434/api/chat` 固定で、送る会話内容はその guest の今回の投稿だけです。ツール呼び出しはありません。モデル未設定なら対応できる挨拶と ping を案内します。[Ollama Chat API](https://docs.ollama.com/api/chat)

```sh
go test ./...
```
