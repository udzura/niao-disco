---
name: niao-disco-enqueue
description: 作業中の Codex セッションから、ユーザーが依頼した進捗・完了・判断待ちの報告を Niao 経由で Discord に送るときに使う。
---

# Niao 経由の進捗報告

依頼された節目に、案件名、実際に確認できた進捗、必要なら相手に判断してほしい点を短く書く。Discord で共有する範囲に合わせ、トークンや私的なログは本文に含めない。

この SKILL.md と同じディレクトリの `scripts/enqueue` を絶対パスで実行する。作業リポジトリはどこでもよい。次の例はユーザー共通の場所にインストールした場合。

```sh
"${CODEX_HOME:-$HOME/.codex}/skills/niao-disco-enqueue/scripts/enqueue" 'project:pr-42:tests-passed' <<'REPORT'
【プロジェクト名】修正後のテストがすべて通ったよ。レビューをお願いします。
REPORT
```

キーは案件と節目を識別する値に置き換える。同じ報告の再試行ではキーを再利用し、別の報告には別のキーを使う。本文は標準入力から渡す。スクリプトは niao-disco の checkout から `enqueue --source progress` を実行する。スキルを単独でコピーして使う場合は、`NIAO_DISCO_ROOT` に設定済みの checkout の絶対パスを指定する。

終了コード 0 は送信キューへの登録成功（登録済みを含む）を示す。Discord への配信は listener が担当する。
