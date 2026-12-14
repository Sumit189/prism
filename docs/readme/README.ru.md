<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="Звёзды на GitHub" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="Последний релиз" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="Лицензия: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="Поддерживаемые платформы: macOS и Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Запуск в Docker" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="Сайт: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <b>Русский</b> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>Это перевод; основной версией считается <a href="../../README.md">README на английском</a>.</sub></p>

<h2 align="center">Код-ревью, которое учится тому, как работает ваша команда.</h2>

<p align="center">
  Self-hosted сервер для AI-ревью кода на GitHub. Вторая модель пытается опровергнуть каждое замечание, прежде чем оно попадёт в ваш pull request, а prism учится правилам вашей команды после каждого merge. Ваши серверы, любая модель.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>Скачать</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>Документация</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>Сайт →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="Комментарий prism в pull request на GitHub: подтверждённое замечание высокой важности в строке 88 файла retry.ts с предложенным изменением" width="960" />
</p>

## Возможности

<table>
<tr>
<td width="50%" valign="middle">

### Ревью каждого pull request

Напишите в pull request комментарий `@prismreview-app review` (имя вашего GitHub App) или поручите prism проверять каждый pull request при открытии и после каждого push. Запустить ревью и дождаться результата может и GitHub Action.

[Триггеры](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [Документация →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="Ввод @prismreview-app review в комментарии на GitHub, затем включение автоматических ревью в настройках prism" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Сводка в самом начале

Один комментарий в pull request, который обновляется по ходу ревью: риск, что изменилось, счётчики и главные подтверждённые замечания, а также ссылка на полное ревью в приложении prism.

[Документация →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="Сводный комментарий prism: риск высокий, 2 подтверждено, 1 опровергнуто верификатором, и таблица подтверждённых замечаний" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Подтверждённые замечания

Один запуск модели проверяет изменение. Второй, независимый запуск пытается опровергнуть каждое замечание, сверяясь с кодом, при желании на другой модели. Опровергнутые замечания никогда не публикуются; те, по которым не удалось прийти к выводу, ждут в приложении решения человека.

[Почему этому можно доверять](../reviews.md#why-its-trustworthy) · [Документация →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="Верификатор проверяет три замечания: два подтверждены, одно опровергнуто и не опубликовано" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Исправления, готовые к commit

Подтверждённые замечания появляются inline прямо на тех строках, к которым относятся, а если есть исправление, то с предложенным изменением GitHub, чтобы автор мог закоммитить его в один клик.

[Документация →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="Inline-комментарий prism к retry.ts:88 с предложенным изменением, закоммиченным из GitHub" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Чат, который сверяется с кодом

Ответьте на GitHub, упомяните приложение или откройте Chat в приложении prism. Прежде чем ответить, prism заново читает код: он либо отстаивает замечание, приводя строки, которые его доказывают, либо соглашается и закрывает обсуждение, если вы правы. Попросите исправление, и он ответит изменением.

[Спросите prism на GitHub](../reviews.md#ask-prism-on-github) · [Документация →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="Разработчик оспаривает замечание, а prism отвечает строкой из send.ts, которая его доказывает" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Учится на каждом merge

Когда pull request смёржен, prism спрашивает в обсуждении, сохранить ли каждый урок: 👍 сохраняет, 👎 отбрасывает, ответ исправляет. Каждую ночь dreaming приводит в порядок правила каждого репозитория на основе того, что ваша команда сделала с замечаниями, с предпросмотром и отменой.

[Документация →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="После merge prism спрашивает, сохранить ли урок, и большой палец вверх добавляет правило в знания репозитория" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Знает, как связаны ваши репозитории

prism строит граф кода каждого указанного репозитория без участия модели и связывает репозитории через общие маршруты, сервисы, топики и пакеты. Ревью показывают, кто зависит от изменения, с `file:line` в каждом репозитории, а Map показывает всю картину.

[Документация →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="Кто зависит от этого изменения: маршрут в prism/billing, который вызывается из prism/web и prism/android, с файлом и строкой" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Безопасность и уязвимости

Ревьюер отслеживает, как чувствительные данные (`SENSITIVE`, `PII`, `SECRET`) попадают в логи, к третьим сторонам и в промпты. Новые и обновлённые зависимости проверяются по OSV.dev: с исправленной версией и с указанием, вызывает ли ваш код уязвимый пакет. Новые критические и высокие уязвимости в основной ветке отправляются в Slack и, при желании, в issue на GitHub.

[Уязвимости](../guide.md#security-advisories) · [Документация →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="Подтверждённое замечание безопасности высокой важности в prism: в axios 1.6.0 есть известная уязвимость, исправленная в 1.7.4, и код, который её вызывает" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

Упомяните `@prism review <PR link>` или введите `/prism review <PR link>`, и prism ответит в треде, когда ревью будет готово. Это собственное Slack-приложение вашей команды, создаётся в несколько кликов, а Socket Mode работает за файрволом. Ревью из Slack выключены для каждого репозитория, пока их не включит администратор.

[Документация →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Запрос к @prism на ревью pull request в канале Slack и ответ prism в треде" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Любая модель, ваши серверы

prism работает на вашей машине, с вашим Postgres и вашим собственным GitHub App. Выберите модель: подписку Claude Code, API Anthropic или OpenAI, бесплатную локальную модель в Ollama или более 100 провайдеров через LiteLLM. Ваш код отправляется только выбранной вами модели.

[Модели](../models.md) · [Бесплатно с локальной моделью](https://prismreview.dev/docs/free-local-model) · [Настройка →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="Ваши серверы. Любая модель. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**Также в комплекте:**

- **[Merge gate](../reviews.md#what-you-get)**: статус `prism` для каждого проверенного commit. Настройте его так, чтобы он падал при подтверждённых замечаниях высокой важности, и сделайте обязательным в защите веток.
- **[Insights](https://prismreview.dev/features/insights)**: что prism опубликовал за последние 90 дней и что с этим стало: подтверждено, опровергнуто, опубликовано и отклонено, по категориям и репозиториям.
- **[Бюджеты](../reviews.md#what-you-get)**: месячный лимит на использование моделей, с токенами и оценкой стоимости для каждого запуска. При достижении лимита автоматическая работа ждёт следующего месяца.
- **[Schedules](../repositories.md)**: все фоновые задачи в одном месте, от сканирования уязвимостей до ночного dreaming, с cron, часовыми поясами и историей запусков.
- **[Визуальное объяснение](../reviews.md#what-you-get)**: графы «до» и «после» того, что меняет pull request, диаграмма последовательности изменённого потока и просмотрщик diff с замечаниями inline.
- **[Инкрементальные повторные ревью](../learning.md#your-decisions)**: новый push проверяет только изменённое, rebase переиспользует прежнее ревью, а вердикты сохраняются.
- **[Чат с репозиторием](../repositories.md)**: спросите, где что-то обрабатывается, и получите ссылки на строки, которые прочитал prism. На Map опишите, как связаны сервисы, и prism предложит связи.
- **[Ваши собственные правила](../learning.md)**: импортируйте правила ревью из markdown-файла. Закоммиченные файлы `CLAUDE.md`, `AGENTS.md` и `REVIEW.md` уже читаются при каждом ревью.
- **[Исправления по запросу](../reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this` возвращает изменение в виде предложения. С Claude Code администратор может разрешить prism делать push в ветку PR.
- **[Вход для команды](../setup.md#team-sign-in-and-shared-tokens-admins)**: вход через Google, роли администратора и участника, секреты, зашифрованные AES-256-GCM, и журнал аудита, где видно, кто что изменил.
- **[Ревьюер в песочнице](../reviews.md#why-its-trustworthy)**: инструменты только для чтения в отдельном worktree на каждое ревью, без shell, без сети и без токенов GitHub.
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: офлайн-прогон сохранённых ревью, чтобы измерить эффект изменения до релиза.

---

## Поддерживаемые модели

prism — это обвязка; модель — это настройка. Верификатор может работать на другой модели, чтобы получить второе мнение от другого семейства моделей.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Логотип Claude Code" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Логотип Anthropic" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="Логотип OpenAI" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Логотип Ollama" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="Логотип LiteLLM" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ любой OpenAI-совместимый endpoint</kbd>
</p>

OpenAI-совместимые — это Azure OpenAI, OpenRouter, vLLM, LM Studio и подобные; LiteLLM добавляет Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek и другие. См. [models.md](../models.md).

---

## Установка

Вам понадобятся `git`, база данных Postgres (версии 13 или новее) и один провайдер моделей. prism сам создаёт свой GitHub App во время настройки.

### macOS и Linux

Скачайте архив для своей машины из **[последнего релиза](https://github.com/Sumit189/prism/releases/latest)**:

| Машина | Файл |
| --- | --- |
| Mac, Apple silicon | `prism-<version>-darwin-arm64.tar.gz` |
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

Или соберите его с помощью Go: `go build -o prism .`

### Docker

`docker-compose.yml` запускает prism вместе с его Postgres:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### Первый запуск

prism выводит ссылку для входа (`http://127.0.0.1:4517/?t=…`) и открывает её. Онбординг спрашивает базу данных (если вы не передали `-db`) и ваш рабочий email, который становится первым администратором. Затем он проводит вас через выбор того, кто может входить, модели (с живой проверкой), GitHub App для prism (создайте его на GitHub в два клика и установите в выбранные репозитории) и репозиториев для ревью. Любой шаг можно потом изменить в Settings.

Полное руководство с флагами, переменными окружения, секретным ключом, входом через Google и вебхуками находится в **[docs/setup.md](../setup.md)**. Чтобы настройку за вас выполнил AI-агент для программирования, см. [deploy/local.md](../../deploy/local.md) или, для командного сервера на Ubuntu, [deploy/production.md](../../deploy/production.md).

---

## Цены и лицензия

prism бесплатен для использования в продакшене:

- для частных лиц и команд, в которых не более **5 человек** были авторами pull request в приватные репозитории, проверенные prism, за любые 30 дней (боты не считаются);
- для ревью **публичных репозиториев**;
- для **некоммерческих организаций**, а также школ и университетов в целях обучения или исследований.

**Командам и компаниям** сверх этого нужна коммерческая лицензия: [свяжитесь с нами](https://prismreview.dev/contact). Они получают сборку, сделанную для них, без футера "Reviewed by prism", без напоминания о бесплатном использовании и без анонимной статистики.

Лицензионных ключей нет, а в бесплатной сборке есть все функции. Раз в день она отправляет **анонимную статистику** (случайный ID установки, версию, ОС и диапазоны числа активных авторов PR и приватных репозиториев; никакого кода, имён или репозиториев), всегда включённую в публичной сборке: [что отправляется](../license.md#privacy-anonymous-stats) · [конфиденциальность](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## Сообщество и поддержка

- **Баги и запросы функций:** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **Вопросы и идеи:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **Безопасность:** пожалуйста, сообщайте об уязвимостях приватно, как описано в [SECURITY.md](../../SECURITY.md).
- **Коммерческая лицензия и помощь с настройкой:** [prismreview.dev/contact](https://prismreview.dev/contact).
- **Сайт:** [prismreview.dev](https://prismreview.dev).
- **Поддержите проект:** поставьте [звезду](https://github.com/Sumit189/prism) этому репозиторию, чтобы следить за новостями.

---

## Разработка

Хотите внести вклад или запустить из исходников? См. [CONTRIBUTING.md](../../CONTRIBUTING.md): как собирать и тестировать, а также Contributor License Agreement, с которым соглашается каждый pull request. [Руководство разработчика](../guide.md) объясняет, как устроен код и какой путь проходит по нему ревью; HTTP API описан в [docs/api.md](../api.md), а релизы — в [docs/releasing.md](../releasing.md).

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="Участники проекта prism" />
</a>

## Лицензия

Исходный код prism доступен по [Business Source License 1.1](../../LICENSE). Каждая версия становится Apache 2.0 через четыре года после публикации. Вы не можете предлагать prism другим в качестве хостингового сервиса код-ревью. Краткое изложение простыми словами — в [docs/license.md](../license.md).
