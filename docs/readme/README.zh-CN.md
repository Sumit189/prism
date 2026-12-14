<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub 星标" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="最新版本" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="许可证：BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="支持的平台：macOS 和 Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="使用 Docker 运行" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="官网：prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <b>中文</b> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>本文为译文，内容以<a href="../../README.md">英文 README</a> 为准。</sub></p>

<h2 align="center">懂你团队开发方式的代码审查。</h2>

<p align="center">
  一个面向 GitHub 的自托管 AI 代码审查服务器。每条审查意见在发到你的 pull request 之前，都会先由第二个模型尝试证伪；prism 还会从每一次合并中学习你团队的规则。服务器是你的，模型随你选。
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>下载</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>文档</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>官网 →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="GitHub pull request 上的一条 prism 评论：retry.ts 第 88 行一条已验证的高严重性问题，附带建议修改" width="960" />
</p>

## 功能

<table>
<tr>
<td width="50%" valign="middle">

### 审查每一个 Pull Request

在 pull request 上评论 `@prismreview-app review`（即你的 GitHub App 的名称），或者让 prism 在每个 pull request 打开时以及每次推送时自动审查。也可以通过 GitHub Action 启动审查并等待结果。

[触发方式](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [文档 →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="在 GitHub 评论中输入 @prismreview-app review，然后在 prism 的设置中开启自动审查" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 摘要一目了然

pull request 上只有一条评论，审查进行时原地更新：风险等级、改动内容、各类计数和最重要的已验证问题，并附有指向 prism 应用中完整审查的链接。

[文档 →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="prism 的摘要评论：风险为高，2 条已验证，1 条被验证器驳回，以及一张已验证问题的表格" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 经过验证的问题

一次模型运行负责审查改动。另一次独立的运行会对照代码逐条尝试驳倒这些问题，如果你愿意，还可以换用另一个模型。被驳回的问题永远不会发布；无法判定的问题会留在应用中等待人工处理。

[为什么值得信赖](../reviews.md#why-its-trustworthy) · [文档 →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="验证器检查三条问题：两条通过验证，一条被驳回且从未发布" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 可直接提交的修复

已验证的问题会以行内评论的形式出现在对应代码行上；如果有修复方案，还会附带 GitHub 建议修改（suggested change），作者一键即可提交。

[文档 →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="retry.ts:88 上的一条 prism 行内评论，附带建议修改，并在 GitHub 上提交" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 会核对代码的对话

在 GitHub 上回复、提及应用，或在 prism 应用中打开 Chat。prism 回答前会重新阅读代码：要么给出能证明问题的代码行并坚持该问题，要么在你说得对时表示认同并解决该讨论。请它修复，它会直接回复修改内容。

[在 GitHub 上询问 prism](../reviews.md#ask-prism-on-github) · [文档 →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="一位开发者对某条问题提出异议，prism 用 send.ts 中能证明该问题的代码行作答" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 从每次合并中学习

pull request 合并后，prism 会在讨论中询问是否保留每条经验：👍 保留，👎 舍弃，回复则可以修正它。每天夜里，dreaming 会根据团队对各条问题的处理方式整理每个仓库的规则，支持预览和撤销。

[文档 →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="合并后 prism 询问 Keep this lesson?，点个赞即可把这条规则加入仓库的经验库" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 了解你的仓库如何相互关联

prism 无需模型即可为每个列出的仓库构建代码图谱，并通过仓库之间共享的路由、服务、主题和包把它们关联起来。审查会指出哪些地方依赖这次改动，并给出每个仓库中的 `file:line`，Map 则把这一切尽收眼底。

[文档 →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="谁依赖这次改动：prism/billing 中的一个路由被 prism/web 和 prism/android 调用，并标出文件和行号" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 安全与漏洞通告

审查器会追踪敏感数据（`SENSITIVE`、`PII`、`SECRET`）流向日志、第三方和提示词的路径。新增和升级的依赖会与 OSV.dev 比对，给出修复版本，并说明你的代码是否调用了存在漏洞的包。主分支上新出现的严重和高危通告会发送到 Slack，也可以按需创建 GitHub issue。

[漏洞通告](../guide.md#security-advisories) · [文档 →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="prism 中一条已验证的高危安全问题：axios 1.6.0 存在已知漏洞，已在 1.7.4 修复，并列出调用它的代码" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

提及 `@prism review <PR link>` 或输入 `/prism review <PR link>`，审查完成后 prism 会在讨论串中回复。它是你团队自己的 Slack 应用，点几下就能创建，Socket Mode 在防火墙后也能正常工作。来自 Slack 的审查在每个仓库上默认关闭，需由管理员开启。

[文档 →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="在 Slack 频道中请 @prism 审查一个 pull request，以及 prism 在讨论串中的回复" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 任意模型，你的服务器

prism 运行在你的机器上，使用你的 Postgres 和你自己的 GitHub App。模型由你挑选：Claude Code 订阅、Anthropic 或 OpenAI API、Ollama 中的免费本地模型，或通过 LiteLLM 接入的 100 多家提供商。你的代码只会发送给你选择的模型。

[模型](../models.md) · [使用本地模型免费运行](https://prismreview.dev/docs/free-local-model) · [安装配置 →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="你的服务器，任意模型。Claude Code、Anthropic、OpenAI、Ollama、LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**此外还包括：**

- **[合并门禁](../reviews.md#what-you-get)**：每个经过审查的提交都会带有一个 `prism` 状态。可将其设置为在出现已验证的高严重性问题时失败，并在分支保护中设为必需。
- **[Insights](https://prismreview.dev/features/insights)**：prism 在过去 90 天里发布了什么、后来结果如何：已验证、被驳回、已发布和被忽略，按类别和仓库统计。
- **[预算](../reviews.md#what-you-get)**：为模型用量设置每月上限，每次运行都会显示 token 数和预估费用。达到上限后，自动任务会等到下个月再执行。
- **[Schedules](../repositories.md)**：所有后台任务集中在一处，从漏洞通告扫描到夜间 dreaming，支持 cron、时区和运行历史。
- **[可视化讲解](../reviews.md#what-you-get)**：用前后对比图展示 pull request 改动了什么，用时序图展示变更后的流程，还有一个行内显示问题的 diff 查看器。
- **[增量复审](../learning.md#your-decisions)**：新的推送只审查改动部分，rebase 会复用之前的审查，判定结果也会沿用。
- **[与仓库对话](../repositories.md)**：询问某个功能在哪里处理，即可获得 prism 读过的代码行链接。在 Map 上描述服务之间如何连接，prism 会提出相应的关联。
- **[导入你的规范](../learning.md)**：从 markdown 文件导入审查规则。已提交的 `CLAUDE.md`、`AGENTS.md` 和 `REVIEW.md` 文件本来就会在每次审查时被读取。
- **[按需修复](../reviews.md#ask-prism-on-github)**：`@prismreview-app please fix this` 会以建议的形式给出修改。使用 Claude Code 时，管理员可以允许 prism 直接推送到 PR 分支。
- **[团队登录](../setup.md#team-sign-in-and-shared-tokens-admins)**：Google 登录、管理员与成员角色、使用 AES-256-GCM 加密的密钥，以及记录谁改了什么的审计日志。
- **[沙箱化的审查器](../reviews.md#why-its-trustworthy)**：每次审查都在独立的 worktree 中使用只读工具，没有 shell、没有网络，也没有 GitHub token。
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**：离线重放已保存的审查，在发布改动之前先量化其效果。

---

## 支持的模型

prism 是运行框架，模型只是一项设置。验证器可以运行在不同的模型上，以便从另一个模型家族获得第二意见。

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Claude Code 标志" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Anthropic 标志" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="OpenAI 标志" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Ollama 标志" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="LiteLLM 标志" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ 任何兼容 OpenAI 的端点</kbd>
</p>

兼容 OpenAI 指的是 Azure OpenAI、OpenRouter、vLLM、LM Studio 等；LiteLLM 还能接入 Gemini、Bedrock、Vertex、Mistral、Groq、DeepSeek 等更多服务。详见 [models.md](../models.md)。

---

## 安装

你需要 `git`、一个 Postgres 数据库（13 或更高版本）以及一个模型提供商。prism 会在安装配置过程中创建自己的 GitHub App。

### macOS 和 Linux

从 **[最新版本](https://github.com/Sumit189/prism/releases/latest)** 下载适合你机器的压缩包：

| 机器 | 文件 |
| --- | --- |
| Mac，Apple 芯片 | `prism-<version>-darwin-arm64.tar.gz` |
| Mac，Intel | `prism-<version>-darwin-amd64.tar.gz` |
| Linux，x86_64 | `prism-<version>-linux-amd64.tar.gz` |
| Linux，arm64 | `prism-<version>-linux-arm64.tar.gz` |

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing    # Linux: sha256sum -c SHA256SUMS --ignore-missing
tar -xzf prism-<version>-darwin-arm64.tar.gz && cd prism-<version>-darwin-arm64
xattr -d com.apple.quarantine prism             # macOS: clear the browser's quarantine flag once

# a local Postgres to try it with
docker run -d --name prism-pg -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=dev -e POSTGRES_DB=prism \
  -p 127.0.0.1:5432:5432 postgres:17-alpine
./prism -db 'postgres://prism:dev@127.0.0.1:5432/prism?sslmode=disable'
```

也可以用 Go 构建：`go build -o prism .`

### Docker

`docker-compose.yml` 会同时运行 prism 及其 Postgres：

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### 首次运行

prism 会打印一个登录链接（`http://127.0.0.1:4517/?t=…`）并自动打开。引导流程会询问数据库（如果你没有传入 `-db`）以及你的工作邮箱，该邮箱将成为第一个管理员。随后它会依次引导你设置谁可以登录、模型（带实时检测）、prism 的 GitHub App（在 GitHub 上点两下即可创建，并安装到你选择的仓库）以及要审查的仓库。每一步之后都可以在 Settings 中修改。

完整指南（包括命令行参数、环境变量、密钥、Google 登录和 webhook）见 **[docs/setup.md](../setup.md)**。如果想让 AI 编程智能体替你完成安装配置，请参阅 [deploy/local.md](../../deploy/local.md)；若要在 Ubuntu 上部署团队服务器，请参阅 [deploy/production.md](../../deploy/production.md)。

---

## 价格与许可

以下情况可免费在生产环境中使用 prism：

- 个人，以及在任意 30 天内，向 prism 审查的私有仓库提交 pull request 的作者最多 **5 人**的团队（机器人不计入）；
- 审查**公开仓库**；
- **非营利组织**，以及用于教学或研究的中小学和大学。

超出上述范围的**团队和公司**需要购买商业许可：[联系我们](https://prismreview.dev/contact)。他们会获得专门构建的版本，其中移除了 "Reviewed by prism" 页脚、免费使用提醒和匿名统计。

没有许可证密钥，免费版本包含所有功能。它每天发送一次**匿名统计**（一个随机安装 ID、版本、操作系统，以及活跃 PR 作者数和私有仓库数的区间；不包含代码、名称或仓库），在公开版本中始终开启：[发送了哪些内容](../license.md#privacy-anonymous-stats) · [隐私政策](https://prismreview.dev/legal/privacy#anonymous-stats)。

---

## 社区与支持

- **Bug 与功能请求：** [GitHub Issues](https://github.com/Sumit189/prism/issues)。
- **问题与想法：** [GitHub Discussions](https://github.com/Sumit189/prism/discussions)。
- **安全：** 请按照 [SECURITY.md](../../SECURITY.md) 中的说明私下报告漏洞。
- **商业许可与安装配置帮助：** [prismreview.dev/contact](https://prismreview.dev/contact)。
- **官网：** [prismreview.dev](https://prismreview.dev)。
- **表示支持：** 为本仓库[点个 star](https://github.com/Sumit189/prism)，关注后续进展。

---

## 开发

想参与贡献或从源码运行？请参阅 [CONTRIBUTING.md](../../CONTRIBUTING.md)：其中介绍了如何构建和测试，以及每个 pull request 都需同意的贡献者许可协议。[开发者指南](../guide.md)说明了代码的组织方式以及一次审查在代码中的流转过程；HTTP API 见 [docs/api.md](../api.md)，发布流程见 [docs/releasing.md](../releasing.md)。

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="prism 贡献者" />
</a>

## 许可证

prism 以 [Business Source License 1.1](../../LICENSE) 源码可用的方式发布。每个版本在发布四年后转为 Apache 2.0。你不得将 prism 作为托管的代码审查服务提供给他人。通俗易懂的摘要见 [docs/license.md](../license.md)。
