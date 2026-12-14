<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub 스타" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="최신 릴리스" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="라이선스: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="지원 플랫폼: macOS 및 Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Docker로 실행" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="웹사이트: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <b>한국어</b> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>이 문서는 번역본이며, 내용은 <a href="../../README.md">영어 README</a>를 기준으로 합니다.</sub></p>

<h2 align="center">팀의 개발 방식을 배우는 코드 리뷰.</h2>

<p align="center">
  GitHub용 셀프 호스팅 AI 코드 리뷰 서버입니다. 모든 지적 사항은 pull request에 올라가기 전에 두 번째 모델이 틀렸음을 증명하려고 검증하며, prism은 머지될 때마다 팀의 규칙을 학습합니다. 서버는 여러분의 것이고, 모델은 무엇이든 쓸 수 있습니다.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>다운로드</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>문서</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>웹사이트 →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="GitHub pull request에 달린 prism 댓글: retry.ts 88번째 줄의 검증된 높은 심각도 지적 사항과 제안된 변경" width="960" />
</p>

## 기능

<table>
<tr>
<td width="50%" valign="middle">

### 모든 Pull Request 리뷰

pull request에 `@prismreview-app review`(여러분의 GitHub App 이름)라고 댓글을 달거나, pull request가 열릴 때와 push할 때마다 prism이 자동으로 리뷰하도록 설정하세요. GitHub Action으로 리뷰를 시작하고 결과를 기다릴 수도 있습니다.

[트리거](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [문서 →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="GitHub 댓글에 @prismreview-app review를 입력한 뒤, prism 설정에서 자동 리뷰를 켜는 모습" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 한눈에 보는 요약

pull request에는 댓글 하나만 달리고, 리뷰가 진행되는 동안 그 자리에서 갱신됩니다. 위험도, 변경 내용, 건수, 주요 검증된 지적 사항을 보여 주며, prism 앱의 전체 리뷰로 가는 링크도 함께 제공합니다.

[문서 →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="prism의 요약 댓글: 위험도 높음, 검증 2건, 검증기가 반박한 1건, 검증된 지적 사항 표" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 검증된 지적 사항

한 번의 모델 실행으로 변경 사항을 리뷰합니다. 이어서 독립적인 두 번째 실행이 각 지적 사항을 코드와 대조해 반박을 시도하며, 원한다면 다른 모델을 사용할 수도 있습니다. 반박된 지적 사항은 절대 게시되지 않고, 판단할 수 없는 항목은 앱에서 사람의 확인을 기다립니다.

[신뢰할 수 있는 이유](../reviews.md#why-its-trustworthy) · [문서 →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="검증기가 세 가지 지적 사항을 확인: 두 건은 검증되고, 한 건은 반박되어 게시되지 않음" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 바로 커밋할 수 있는 수정

검증된 지적 사항은 해당 줄에 인라인으로 달리며, 수정 방법이 있으면 GitHub 제안된 변경(suggested change)으로 함께 제공되어 작성자가 클릭 한 번으로 커밋할 수 있습니다.

[문서 →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="retry.ts:88에 달린 prism 인라인 댓글과 제안된 변경을 GitHub에서 커밋하는 모습" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 코드를 확인하는 채팅

GitHub에서 답글을 달거나, 앱을 멘션하거나, prism 앱에서 Chat을 여세요. prism은 답하기 전에 코드를 다시 읽습니다. 근거가 되는 줄을 제시하며 지적 사항을 유지하거나, 여러분의 말이 맞으면 동의하고 스레드를 해결합니다. 수정을 요청하면 변경 내용으로 답합니다.

[GitHub에서 prism에게 묻기](../reviews.md#ask-prism-on-github) · [문서 →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="개발자가 지적 사항에 반박하자 prism이 이를 증명하는 send.ts의 줄로 답하는 모습" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 머지할 때마다 학습

pull request가 머지되면 prism은 스레드에서 각 교훈을 유지할지 묻습니다. 👍는 유지, 👎는 삭제, 답글은 수정입니다. 매일 밤 dreaming이 팀이 지적 사항을 어떻게 처리했는지를 바탕으로 각 저장소의 규칙을 정리하며, 미리 보기와 되돌리기를 지원합니다.

[문서 →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="머지 후 prism이 Keep this lesson?이라고 묻고, 엄지척 반응으로 해당 규칙이 저장소의 학습 내용에 추가되는 모습" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 저장소 간 연결 파악

prism은 모델 없이 등록된 모든 저장소의 코드 그래프를 만들고, 저장소들이 공유하는 라우트, 서비스, 토픽, 패키지를 통해 서로 연결합니다. 리뷰에서는 각 저장소의 `file:line`과 함께 누가 이 변경에 의존하는지 알려 주며, Map에서 이 모든 것을 한눈에 볼 수 있습니다.

[문서 →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="이 변경에 의존하는 곳: prism/web과 prism/android에서 호출하는 prism/billing의 라우트, 파일과 줄 번호 포함" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 보안 및 권고

리뷰어는 민감한 데이터(`SENSITIVE`, `PII`, `SECRET`)가 로그, 서드파티, 프롬프트로 흘러가는 경로를 추적합니다. 새로 추가되거나 업그레이드된 의존성은 OSV.dev와 대조하여, 수정된 버전과 여러분의 코드가 취약한 패키지를 호출하는지 여부를 알려 줍니다. 메인 브랜치에서 새로 발견된 critical 및 high 권고는 Slack으로 전송되며, 원하면 GitHub issue로도 생성됩니다.

[보안 권고](../guide.md#security-advisories) · [문서 →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="prism의 검증된 높은 심각도 보안 지적 사항: axios 1.6.0에 알려진 취약점이 있으며 1.7.4에서 수정됨, 이를 호출하는 코드도 표시" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

`@prism review <PR link>`로 멘션하거나 `/prism review <PR link>`를 입력하면, 리뷰가 끝났을 때 prism이 스레드에 답합니다. 몇 번의 클릭으로 만드는 팀 전용 Slack 앱이며, Socket Mode 덕분에 방화벽 뒤에서도 동작합니다. Slack에서 요청하는 리뷰는 관리자가 켜기 전까지 저장소별로 꺼져 있습니다.

[문서 →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Slack 채널에서 @prism에게 pull request 리뷰를 요청하고, prism이 스레드에 답하는 모습" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 어떤 모델이든, 여러분의 서버에서

prism은 여러분의 Postgres와 여러분만의 GitHub App을 사용해 여러분의 머신에서 실행됩니다. 모델은 직접 고르세요: Claude Code 구독, Anthropic 또는 OpenAI API, Ollama의 무료 로컬 모델, 또는 LiteLLM을 통한 100개 이상의 제공자. 코드는 여러분이 선택한 모델에만 전송됩니다.

[모델](../models.md) · [로컬 모델로 무료 사용](https://prismreview.dev/docs/free-local-model) · [설정 →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="여러분의 서버, 어떤 모델이든. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**그 밖의 기능:**

- **[머지 게이트](../reviews.md#what-you-get)**: 리뷰된 모든 커밋에 `prism` 상태가 표시됩니다. 검증된 높은 심각도 지적 사항이 있으면 실패하도록 설정하고, 브랜치 보호에서 필수로 지정할 수 있습니다.
- **[Insights](https://prismreview.dev/features/insights)**: 지난 90일 동안 prism이 게시한 내용과 그 결과(검증, 반박, 게시, 기각)를 카테고리와 저장소별로 보여 줍니다.
- **[예산](../reviews.md#what-you-get)**: 모델 사용량의 월간 한도를 설정하고, 실행마다 토큰 수와 예상 비용을 확인할 수 있습니다. 한도에 도달하면 자동 작업은 다음 달까지 대기합니다.
- **[Schedules](../repositories.md)**: 권고 스캔부터 야간 dreaming까지 모든 백그라운드 작업을 한곳에서 관리하며, cron, 시간대, 실행 기록을 지원합니다.
- **[시각적 설명](../reviews.md#what-you-get)**: pull request가 무엇을 바꾸는지 보여 주는 변경 전후 그래프, 변경된 흐름의 시퀀스 다이어그램, 지적 사항이 인라인으로 표시되는 diff 뷰어.
- **[증분 재리뷰](../learning.md#your-decisions)**: 새 push는 변경된 부분만 리뷰하고, rebase는 이전 리뷰를 재사용하며, 판정도 그대로 이어집니다.
- **[저장소와 채팅](../repositories.md)**: 어떤 처리가 어디서 이뤄지는지 물으면 prism이 읽은 줄로 가는 링크를 받을 수 있습니다. Map에서 서비스 간 연결 방식을 설명하면 prism이 링크를 제안합니다.
- **[가이드라인 가져오기](../learning.md)**: markdown 파일에서 리뷰 규칙을 가져올 수 있습니다. 커밋된 `CLAUDE.md`, `AGENTS.md`, `REVIEW.md` 파일은 이미 모든 리뷰에서 읽힙니다.
- **[요청 시 수정](../reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this`라고 하면 변경 내용을 제안으로 받습니다. Claude Code를 사용하면 관리자가 prism이 PR 브랜치에 직접 push하도록 허용할 수 있습니다.
- **[팀 로그인](../setup.md#team-sign-in-and-shared-tokens-admins)**: Google 로그인, 관리자와 멤버 역할, AES-256-GCM으로 암호화된 시크릿, 누가 무엇을 바꿨는지 기록하는 감사 로그.
- **[샌드박스화된 리뷰어](../reviews.md#why-its-trustworthy)**: 리뷰마다 별도의 worktree에서 읽기 전용 도구만 사용하며, 셸, 네트워크, GitHub 토큰은 없습니다.
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: 저장된 리뷰를 오프라인으로 재실행해, 배포 전에 변경의 효과를 측정합니다.

---

## 지원 모델

prism은 하네스이고, 모델은 설정 항목일 뿐입니다. 검증기를 다른 모델에서 실행하면 다른 모델 계열로부터 두 번째 의견을 받을 수 있습니다.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Claude Code 로고" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Anthropic 로고" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="OpenAI 로고" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Ollama 로고" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="LiteLLM 로고" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ OpenAI 호환 엔드포인트라면 무엇이든</kbd>
</p>

OpenAI 호환이란 Azure OpenAI, OpenRouter, vLLM, LM Studio 등을 말하며, LiteLLM을 쓰면 Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek 등도 사용할 수 있습니다. 자세한 내용은 [models.md](../models.md)를 참고하세요.

---

## 설치

`git`, Postgres 데이터베이스(13 이상), 모델 제공자 하나가 필요합니다. prism은 설정 과정에서 자체 GitHub App을 만듭니다.

### macOS 및 Linux

**[최신 릴리스](https://github.com/Sumit189/prism/releases/latest)** 페이지에서 사용 중인 머신에 맞는 아카이브를 내려받으세요:

| 머신 | 파일 |
| --- | --- |
| Mac, Apple 실리콘 | `prism-<version>-darwin-arm64.tar.gz` |
| Mac, Intel | `prism-<version>-darwin-amd64.tar.gz` |
| Linux, x86_64 | `prism-<version>-linux-amd64.tar.gz` |
| Linux, arm64 | `prism-<version>-linux-arm64.tar.gz` |

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing    # Linux: sha256sum -c SHA256SUMS --ignore-missing
tar -xzf prism-<version>-darwin-arm64.tar.gz && cd prism-<version>-darwin-arm64
xattr -d com.apple.quarantine prism             # macOS: clear the browser's quarantine flag once

# a local Postgres to try it with
docker run -d --name prism-pg -e POSTGRES_USER=prism -e POSTGRES_PASSWORD=dev -e POSTGRES_DB=prism \
  -p 127.0.0.1:5432:5432 postgres:17-alpine
./prism -db 'postgres://prism:dev@127.0.0.1:5432/prism?sslmode=disable'
```

Go로 직접 빌드할 수도 있습니다: `go build -o prism .`

### Docker

`docker-compose.yml`은 prism과 Postgres를 함께 실행합니다:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### 첫 실행

prism은 로그인 링크(`http://127.0.0.1:4517/?t=…`)를 출력하고 자동으로 엽니다. 온보딩에서는 데이터베이스(`-db`를 지정하지 않은 경우)와 업무용 이메일을 묻고, 이 이메일이 첫 번째 관리자가 됩니다. 이어서 누가 로그인할 수 있는지, 모델(실시간 확인 포함), prism의 GitHub App(GitHub에서 두 번 클릭으로 만들고 선택한 저장소에 설치), 리뷰할 저장소를 차례로 안내합니다. 모든 단계는 나중에 Settings에서 바꿀 수 있습니다.

플래그, 환경 변수, 시크릿 키, Google 로그인, webhook을 포함한 전체 가이드는 **[docs/setup.md](../setup.md)** 문서에 있습니다. AI 코딩 에이전트에게 설정을 맡기려면 [deploy/local.md](../../deploy/local.md)를, Ubuntu에서 팀 서버를 운영하려면 [deploy/production.md](../../deploy/production.md)를 참고하세요.

---

## 가격 및 라이선스

prism은 다음의 경우 프로덕션 환경에서 무료로 사용할 수 있습니다:

- 개인, 그리고 임의의 30일 동안 prism이 리뷰한 비공개 저장소에 pull request를 작성한 사람이 최대 **5명**인 팀(봇은 제외);
- **공개 저장소** 리뷰;
- **비영리 단체**, 그리고 교육 또는 연구 목적의 학교와 대학.

이를 넘어서는 **팀과 기업**은 상용 라이선스가 필요합니다: [문의하기](https://prismreview.dev/contact). 이들에게는 "Reviewed by prism" 푸터, 무료 사용 알림, 익명 통계를 제거한 전용 빌드 패키지가 제공됩니다.

라이선스 키는 없으며, 무료 빌드에 모든 기능이 포함되어 있습니다. 무료 빌드는 하루 한 번 **익명 통계**(무작위 설치 ID, 버전, OS, 활성 PR 작성자 수와 비공개 저장소 수의 범위. 코드, 이름, 저장소는 포함하지 않음)를 전송하며, 공개 빌드에서는 항상 켜져 있습니다: [전송되는 내용](../license.md#privacy-anonymous-stats) · [개인정보 처리방침](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## 커뮤니티 및 지원

- **버그 및 기능 요청:** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **질문 및 아이디어:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **보안:** 취약점은 [SECURITY.md](../../SECURITY.md)에 설명된 대로 비공개로 제보해 주세요.
- **상용 라이선스 및 설정 지원:** [prismreview.dev/contact](https://prismreview.dev/contact).
- **웹사이트:** [prismreview.dev](https://prismreview.dev).
- **응원하기:** 이 저장소에 [스타](https://github.com/Sumit189/prism)를 눌러 소식을 받아 보세요.

---

## 개발

기여하거나 소스에서 직접 실행하고 싶으신가요? [CONTRIBUTING.md](../../CONTRIBUTING.md)를 참고하세요. 빌드와 테스트 방법, 그리고 모든 pull request가 동의하는 기여자 라이선스 계약(CLA)이 설명되어 있습니다. [개발자 가이드](../guide.md)는 코드 구성과 리뷰 하나가 코드 안에서 어떻게 흘러가는지 설명합니다. HTTP API는 [docs/api.md](../api.md)에, 릴리스 절차는 [docs/releasing.md](../releasing.md)에 있습니다.

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="prism 기여자" />
</a>

## 라이선스

prism은 [Business Source License 1.1](../../LICENSE)에 따라 소스가 공개되어 있습니다. 각 버전은 공개 후 4년이 지나면 Apache 2.0이 됩니다. prism을 호스팅형 코드 리뷰 서비스로 다른 사람에게 제공할 수는 없습니다. 쉽게 풀어 쓴 요약은 [docs/license.md](../license.md)에 있습니다.
