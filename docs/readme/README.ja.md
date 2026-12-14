<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub スター" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="最新リリース" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="ライセンス: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="対応プラットフォーム: macOS と Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Docker で実行" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="ウェブサイト: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <b>日本語</b> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>これは翻訳版です。内容は<a href="../../README.md">英語版 README</a> が正となります。</sub></p>

<h2 align="center">チームの開発スタイルを学ぶコードレビュー。</h2>

<p align="center">
  GitHub 向けのセルフホスト型 AI コードレビューサーバーです。すべての指摘は、pull request に届く前に別のモデルが誤りを証明しようと検証します。さらに prism は、マージのたびにチームのルールを学習します。サーバーはあなたのもの、モデルは自由に選べます。
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>ダウンロード</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>ドキュメント</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>ウェブサイト →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="GitHub の pull request に付いた prism のコメント: retry.ts 88 行目の検証済み・重大度高の指摘と、提案された変更" width="960" />
</p>

## 機能

<table>
<tr>
<td width="50%" valign="middle">

### すべての Pull Request をレビュー

pull request に `@prismreview-app review`（あなたの GitHub App の名前）とコメントするか、pull request が開かれたときと push のたびに prism が自動でレビューするよう設定できます。GitHub Action からレビューを開始して結果を待つこともできます。

[トリガー](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [ドキュメント →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="GitHub のコメントに @prismreview-app review と入力し、prism の設定で自動レビューをオンにする様子" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 最初にサマリー

pull request へのコメントは 1 件だけで、レビューの進行に合わせてその場で更新されます。リスク、変更内容、件数、主な検証済みの指摘をまとめ、prism アプリ内の完全なレビューへのリンクも付きます。

[ドキュメント →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="prism のサマリーコメント: リスクは高、検証済み 2 件、検証者による反証 1 件、検証済みの指摘の表" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 検証済みの指摘

1 回目のモデル実行で変更をレビューします。続いて独立した 2 回目の実行が、各指摘をコードに照らして反証しようとします。必要なら別のモデルを使うこともできます。反証された指摘は投稿されず、判断がつかないものはアプリ内で人による確認を待ちます。

[信頼できる理由](../reviews.md#why-its-trustworthy) · [ドキュメント →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="検証者が 3 件の指摘を確認: 2 件は検証済み、1 件は反証され投稿されない" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### そのままコミットできる修正

検証済みの指摘は該当する行にインラインで付き、修正がある場合は GitHub の suggested change として提示されるので、作成者はワンクリックでコミットできます。

[ドキュメント →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="retry.ts:88 に付いた prism のインラインコメントと提案された変更を、GitHub からコミットする様子" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### コードを確かめて答えるチャット

GitHub で返信する、アプリをメンションする、または prism アプリで Chat を開きます。prism は回答する前にコードを読み直します。根拠となる行を示して指摘を維持するか、あなたが正しければ同意してスレッドを解決します。修正を頼めば、変更内容を返信します。

[GitHub で prism に質問する](../reviews.md#ask-prism-on-github) · [ドキュメント →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="開発者が指摘に反論し、prism が根拠となる send.ts の行を示して回答する様子" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### マージのたびに学習

pull request がマージされると、prism はスレッドで各教訓を残すかどうかを尋ねます。👍 で残し、👎 で捨て、返信すれば修正できます。毎晩、dreaming がチームによる指摘の扱いをもとに各リポジトリのルールを整理します。プレビューと取り消しにも対応しています。

[ドキュメント →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="マージ後に prism が Keep this lesson? と尋ね、サムズアップでそのルールがリポジトリの学習内容に追加される様子" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### リポジトリ間のつながりを把握

prism はモデルを使わずに、登録されたすべてのリポジトリのコードグラフを構築し、共有しているルート、サービス、トピック、パッケージを通じてリポジトリ同士を結び付けます。レビューでは変更に依存している箇所を各リポジトリの `file:line` 付きで示し、Map ではその全体を確認できます。

[ドキュメント →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="この変更に依存しているもの: prism/billing のルートが prism/web と prism/android から呼び出されており、ファイルと行番号も表示" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### セキュリティとアドバイザリ

レビュアーは機密データ（`SENSITIVE`、`PII`、`SECRET`）がログ、サードパーティ、プロンプトへ流れる経路を追跡します。新規追加・アップグレードされた依存関係は OSV.dev と照合され、修正済みバージョンと、あなたのコードが脆弱なパッケージを呼び出しているかどうかが示されます。メインブランチで新たに見つかった critical および high のアドバイザリは Slack に通知され、必要なら GitHub issue も作成されます。

[アドバイザリ](../guide.md#security-advisories) · [ドキュメント →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="prism での検証済み・重大度高のセキュリティ指摘: axios 1.6.0 には既知の脆弱性があり 1.7.4 で修正済み、呼び出し元のコードも表示" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

`@prism review <PR link>` とメンションするか `/prism review <PR link>` と入力すると、レビュー完了後に prism がスレッドで返信します。チーム専用の Slack アプリを数クリックで作成でき、Socket Mode によりファイアウォールの内側でも動作します。Slack からのレビューは、管理者が有効にするまでリポジトリごとにオフになっています。

[ドキュメント →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Slack チャンネルで @prism に pull request のレビューを依頼し、prism がスレッドで回答する様子" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### どんなモデルでも、あなたのサーバーで

prism はあなたのマシン上で、あなたの Postgres と専用の GitHub App を使って動作します。モデルは自由に選べます: Claude Code のサブスクリプション、Anthropic または OpenAI の API、Ollama の無料ローカルモデル、あるいは LiteLLM 経由の 100 以上のプロバイダー。コードが送信されるのは、あなたが選んだモデルだけです。

[モデル](../models.md) · [ローカルモデルなら無料](https://prismreview.dev/docs/free-local-model) · [セットアップ →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="あなたのサーバーで、どんなモデルでも。Claude Code、Anthropic、OpenAI、Ollama、LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**その他の機能:**

- **[マージゲート](../reviews.md#what-you-get)**: レビューされたすべてのコミットに `prism` ステータスが付きます。検証済みの重大度高の指摘があれば失敗するよう設定し、ブランチ保護で必須にできます。
- **[Insights](https://prismreview.dev/features/insights)**: 過去 90 日間に prism が投稿した内容と、その後どうなったか（検証済み、反証、投稿、却下）を、カテゴリ別・リポジトリ別に表示します。
- **[予算](../reviews.md#what-you-get)**: モデル使用量の月間上限を設定でき、実行ごとにトークン数と推定コストを表示します。上限に達すると、自動処理は翌月まで待機します。
- **[Schedules](../repositories.md)**: アドバイザリスキャンから夜間の dreaming まで、すべてのバックグラウンドジョブを一か所で管理でき、cron、タイムゾーン、実行履歴に対応しています。
- **[ビジュアル解説](../reviews.md#what-you-get)**: pull request による変更の前後を示すグラフ、変更されたフローのシーケンス図、指摘をインライン表示する diff ビューアー。
- **[差分再レビュー](../learning.md#your-decisions)**: 新しい push では変更部分だけをレビューし、rebase では以前のレビューを再利用し、判定も引き継がれます。
- **[リポジトリとのチャット](../repositories.md)**: ある処理がどこで行われているかを尋ねると、prism が読んだ行へのリンクが返ってきます。Map 上でサービス同士のつながりを説明すれば、prism がリンクを提案します。
- **[独自のガイドラインを持ち込み](../learning.md)**: markdown ファイルからレビュールールをインポートできます。コミット済みの `CLAUDE.md`、`AGENTS.md`、`REVIEW.md` ファイルは、すでにすべてのレビューで読み込まれています。
- **[依頼に応じた修正](../reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this` で変更が提案として返ってきます。Claude Code を使う場合、管理者は prism が PR ブランチへ直接 push するのを許可できます。
- **[チームサインイン](../setup.md#team-sign-in-and-shared-tokens-admins)**: Google サインイン、管理者とメンバーのロール、AES-256-GCM で暗号化されたシークレット、誰が何を変更したかを記録する監査ログ。
- **[サンドボックス化されたレビュアー](../reviews.md#why-its-trustworthy)**: レビューごとの worktree で読み取り専用ツールのみを使用し、シェル、ネットワーク、GitHub トークンは一切ありません。
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: 保存したレビューをオフラインで再実行し、リリース前に変更の効果を測定します。

---

## 対応モデル

prism はハーネスであり、モデルは設定のひとつにすぎません。検証者を別のモデルで実行すれば、別のモデルファミリーからセカンドオピニオンを得られます。

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Claude Code のロゴ" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Anthropic のロゴ" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="OpenAI のロゴ" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Ollama のロゴ" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="LiteLLM のロゴ" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ OpenAI 互換の任意のエンドポイント</kbd>
</p>

OpenAI 互換とは、Azure OpenAI、OpenRouter、vLLM、LM Studio などを指します。LiteLLM を使えば Gemini、Bedrock、Vertex、Mistral、Groq、DeepSeek なども利用できます。詳しくは [models.md](../models.md) をご覧ください。

---

## インストール

必要なのは `git`、Postgres データベース（13 以降）、そしてモデルプロバイダー 1 つです。prism はセットアップ中に専用の GitHub App を作成します。

### macOS と Linux

**[最新リリース](https://github.com/Sumit189/prism/releases/latest)** から、お使いのマシン向けのアーカイブをダウンロードしてください:

| マシン | ファイル |
| --- | --- |
| Mac、Apple シリコン | `prism-<version>-darwin-arm64.tar.gz` |
| Mac、Intel | `prism-<version>-darwin-amd64.tar.gz` |
| Linux、x86_64 | `prism-<version>-linux-amd64.tar.gz` |
| Linux、arm64 | `prism-<version>-linux-arm64.tar.gz` |

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing    # Linux: sha256sum -c SHA256SUMS --ignore-missing
tar -xzf prism-<version>-darwin-arm64.tar.gz && cd prism-<version>-darwin-arm64
xattr -d com.apple.quarantine prism             # macOS: clear the browser's quarantine flag once

# a local Postgres to try it with
docker run -d --name prism-pg -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=dev -e POSTGRES_DB=prism \
  -p 127.0.0.1:5432:5432 postgres:17-alpine
./prism -db 'postgres://prism:dev@127.0.0.1:5432/prism?sslmode=disable'
```

Go でビルドすることもできます: `go build -o prism .`

### Docker

`docker-compose.yml` で prism とその Postgres をまとめて起動できます:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### 初回起動

prism はサインインリンク（`http://127.0.0.1:4517/?t=…`）を表示し、自動で開きます。オンボーディングでは、データベース（`-db` を指定しなかった場合）と仕事用のメールアドレスを尋ねられ、そのアドレスが最初の管理者になります。続いて、誰がサインインできるか、モデル（その場で接続を確認）、prism の GitHub App（GitHub 上で 2 クリックで作成し、選んだリポジトリにインストール）、レビュー対象のリポジトリを順に設定します。どの手順も後から Settings で変更できます。

フラグ、環境変数、シークレットキー、Google サインイン、webhook を含む完全なガイドは **[docs/setup.md](../setup.md)** にあります。AI コーディングエージェントにセットアップを任せたい場合は [deploy/local.md](../../deploy/local.md) を、Ubuntu 上のチーム用サーバーについては [deploy/production.md](../../deploy/production.md) を参照してください。

---

## 料金とライセンス

prism は、次の場合に本番環境で無料で利用できます:

- 個人、および任意の 30 日間に prism がレビューしたプライベートリポジトリへ pull request を作成した人が最大 **5 人**のチーム（ボットは数えません）。
- **パブリックリポジトリ**のレビュー。
- **非営利団体**、および教育・研究目的の学校や大学。

これを超える**チームや企業**には商用ライセンスが必要です: [お問い合わせ](https://prismreview.dev/contact)。専用にビルドされたパッケージが提供され、"Reviewed by prism" フッター、無料利用のリマインダー、匿名統計が取り除かれています。

ライセンスキーはなく、無料版ですべての機能を利用できます。無料版は 1 日 1 回**匿名統計**（ランダムなインストール ID、バージョン、OS、アクティブな PR 作成者数とプライベートリポジトリ数の範囲。コード、名前、リポジトリは含みません）を送信し、公開ビルドでは常に有効です: [送信される内容](../license.md#privacy-anonymous-stats) · [プライバシー](https://prismreview.dev/legal/privacy#anonymous-stats)。

---

## コミュニティとサポート

- **バグ報告と機能リクエスト:** [GitHub Issues](https://github.com/Sumit189/prism/issues)。
- **質問とアイデア:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions)。
- **セキュリティ:** 脆弱性は [SECURITY.md](../../SECURITY.md) に記載の方法で非公開にご報告ください。
- **商用ライセンスとセットアップの支援:** [prismreview.dev/contact](https://prismreview.dev/contact)。
- **ウェブサイト:** [prismreview.dev](https://prismreview.dev)。
- **応援する:** このリポジトリに[スター](https://github.com/Sumit189/prism)を付けて、最新情報をフォローしてください。

---

## 開発

コントリビュートしたい、またはソースから実行したい場合は [CONTRIBUTING.md](../../CONTRIBUTING.md) をご覧ください。ビルドとテストの方法、そしてすべての pull request が同意するコントリビューターライセンス契約について説明しています。[開発者ガイド](../guide.md)ではコードの構成と、レビューがコード内をどのように流れるかを解説しています。HTTP API は [docs/api.md](../api.md)、リリース手順は [docs/releasing.md](../releasing.md) にあります。

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="prism のコントリビューター" />
</a>

## ライセンス

prism は [Business Source License 1.1](../../LICENSE) のもとでソースが公開されています。各バージョンは公開から 4 年後に Apache 2.0 になります。prism をホスト型のコードレビューサービスとして他者に提供することはできません。平易な言葉での要約は [docs/license.md](../license.md) にあります。
