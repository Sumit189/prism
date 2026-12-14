<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub-Sterne" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="Neueste Version" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="Lizenz: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="Unterstützte Plattformen: macOS und Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Mit Docker ausführen" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="Website: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <b>Deutsch</b> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>Dies ist eine Übersetzung; maßgeblich ist das <a href="../../README.md">englische README</a>.</sub></p>

<h2 align="center">Code-Review, das lernt, wie Ihr Team entwickelt.</h2>

<p align="center">
  Ein selbst gehosteter KI-Code-Review-Server für GitHub. Ein zweites Modell versucht, jeden Befund zu widerlegen, bevor er in Ihrem Pull Request landet, und prism lernt mit jedem Merge die Regeln Ihres Teams. Ihre Server, jedes Modell.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>Download</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>Dokumentation</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>Website →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="Ein prism-Kommentar in einem GitHub-Pull-Request: ein verifizierter Befund mit hohem Schweregrad in retry.ts, Zeile 88, mit einer vorgeschlagenen Änderung" width="960" />
</p>

## Funktionen

<table>
<tr>
<td width="50%" valign="middle">

### Jeder Pull Request wird geprüft

Kommentieren Sie `@prismreview-app review` (der Name Ihrer GitHub App) in einem Pull Request, oder lassen Sie prism jeden Pull Request beim Öffnen und bei jedem Push prüfen. Auch eine GitHub Action kann das Review starten und auf das Ergebnis warten.

[Auslöser](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [Dokumentation →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="@prismreview-app review wird in einen GitHub-Kommentar getippt, danach werden automatische Reviews in den prism-Einstellungen aktiviert" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Eine Zusammenfassung vorab

Ein einziger Kommentar im Pull Request, der während des Reviews laufend aktualisiert wird: das Risiko, was sich geändert hat, die Zahlen und die wichtigsten verifizierten Befunde, mit einem Link zum vollständigen Review in der prism-App.

[Dokumentation →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="Der Zusammenfassungskommentar von prism: Risiko hoch, 2 verifiziert, 1 vom Verifier widerlegt, und eine Tabelle der verifizierten Befunde" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Verifizierte Befunde

Ein Modelldurchlauf prüft die Änderung. Ein zweiter, unabhängiger Durchlauf versucht, jeden Befund anhand des Codes zu widerlegen, auf Wunsch mit einem anderen Modell. Widerlegte Befunde werden nie gepostet; solche, die sich nicht klären lassen, warten in der App auf einen Menschen.

[Warum es vertrauenswürdig ist](../reviews.md#why-its-trustworthy) · [Dokumentation →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="Der Verifier prüft drei Befunde: zwei verifiziert, einer widerlegt und nie gepostet" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Fixes zum direkten Committen

Verifizierte Befunde erscheinen inline an den Zeilen, die sie betreffen, mit einer GitHub Suggested Change, wenn es einen Fix gibt, sodass der Autor ihn mit einem Klick committen kann.

[Dokumentation →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="Ein Inline-Kommentar von prism zu retry.ts:88 mit einer vorgeschlagenen Änderung, direkt aus GitHub committet" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Ein Chat, der den Code prüft

Antworten Sie auf GitHub, erwähnen Sie die App oder öffnen Sie Chat in der prism-App. prism liest den Code erneut, bevor es antwortet: Es hält an einem Befund fest und nennt die Zeilen, die ihn belegen, oder gibt Ihnen recht und löst den Thread auf, wenn Sie richtig liegen. Bitten Sie um einen Fix, und es antwortet mit der Änderung.

[prism auf GitHub fragen](../reviews.md#ask-prism-on-github) · [Dokumentation →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="Ein Entwickler widerspricht einem Befund, und prism antwortet mit der Zeile in send.ts, die ihn belegt" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Lernt aus jedem Merge

Wenn ein Pull Request gemergt wird, fragt prism im Thread, ob jede Lektion behalten werden soll: 👍 behält sie, 👎 verwirft sie, eine Antwort korrigiert sie. Jede Nacht räumt die Dreaming-Funktion die Regeln jedes Repositorys auf, anhand dessen, was Ihr Team mit den Befunden gemacht hat, mit Vorschau und Rückgängig-Funktion.

[Dokumentation →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="Nach dem Merge fragt prism Keep this lesson?, und ein Daumen hoch fügt die Regel zu den Learnings des Repositorys hinzu" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Kennt die Verbindungen Ihrer Repos

prism erstellt ohne Modell einen Code-Graphen jedes eingetragenen Repositorys und verknüpft Repositorys über die Routen, Services, Topics und Pakete, die sie gemeinsam nutzen. Reviews zeigen, wer von einer Änderung abhängt, mit `file:line` in jedem Repository, und die Map zeigt alles auf einen Blick.

[Dokumentation →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="Wer von dieser Änderung abhängt: eine Route in prism/billing, aufgerufen aus prism/web und prism/android, mit Datei und Zeile" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Sicherheit und Advisories

Der Reviewer verfolgt sensible Daten (`SENSITIVE`, `PII`, `SECRET`) bis in Logs, zu Drittanbietern und in Prompts. Neue und aktualisierte Abhängigkeiten werden gegen OSV.dev geprüft, mit der behobenen Version und der Angabe, ob Ihr Code das verwundbare Paket aufruft. Neue kritische und hohe Advisories auf dem Hauptbranch gehen an Slack und, auf Wunsch, in ein GitHub-Issue.

[Advisories](../guide.md#security-advisories) · [Dokumentation →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="Ein verifizierter Sicherheitsbefund mit hohem Schweregrad in prism: axios 1.6.0 hat eine bekannte Schwachstelle, behoben in 1.7.4, mit dem Code, der es aufruft" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

Erwähnen Sie `@prism review <PR link>` oder tippen Sie `/prism review <PR link>`, und prism antwortet im Thread, sobald das Review fertig ist. Es ist die eigene Slack-App Ihres Teams, in wenigen Klicks erstellt, und Socket Mode funktioniert hinter einer Firewall. Reviews aus Slack bleiben für jedes Repository deaktiviert, bis ein Admin sie einschaltet.

[Dokumentation →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="@prism wird in einem Slack-Channel um das Review eines Pull Requests gebeten, und prism antwortet im Thread" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Jedes Modell, Ihre Server

prism läuft auf Ihrem Rechner, mit Ihrem Postgres und Ihrer eigenen GitHub App. Wählen Sie das Modell: ein Claude-Code-Abonnement, die Anthropic- oder OpenAI-API, ein kostenloses lokales Modell in Ollama oder über 100 Anbieter via LiteLLM. Ihr Code wird nur an das Modell gesendet, das Sie auswählen.

[Modelle](../models.md) · [Kostenlos mit einem lokalen Modell](https://prismreview.dev/docs/free-local-model) · [Einrichtung →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="Ihre Server. Jedes Modell. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**Außerdem enthalten:**

- **[Merge-Gate](../reviews.md#what-you-get)**: ein `prism`-Status auf jedem geprüften Commit. Lassen Sie ihn bei verifizierten hohen Befunden fehlschlagen und machen Sie ihn in der Branch Protection zur Pflicht.
- **[Insights](https://prismreview.dev/features/insights)**: was prism in den letzten 90 Tagen gepostet hat und was daraus wurde: verifiziert, widerlegt, gepostet und verworfen, nach Kategorie und Repository.
- **[Budgets](../reviews.md#what-you-get)**: ein monatliches Limit für die Modellnutzung, mit Tokens und geschätzten Kosten für jeden Durchlauf. Ist das Limit erreicht, wartet automatische Arbeit bis zum nächsten Monat.
- **[Schedules](../repositories.md)**: alle Hintergrundjobs an einem Ort, vom Advisory-Scan bis zum nächtlichen Dreaming, mit Cron, Zeitzonen und Ausführungsverlauf.
- **[Visuelle Erklärung](../reviews.md#what-you-get)**: Vorher-Nachher-Graphen dessen, was ein Pull Request ändert, ein Sequenzdiagramm des geänderten Ablaufs und ein Diff-Viewer mit Inline-Befunden.
- **[Inkrementelle Re-Reviews](../learning.md#your-decisions)**: Ein neuer Push prüft nur, was sich geändert hat, ein Rebase verwendet das frühere Review wieder, und Urteile bleiben erhalten.
- **[Chat mit einem Repository](../repositories.md)**: Fragen Sie, wo etwas behandelt wird, und erhalten Sie Links zu den Zeilen, die prism gelesen hat. Beschreiben Sie auf der Map, wie Services zusammenhängen, und prism schlägt die Verknüpfungen vor.
- **[Eigene Richtlinien mitbringen](../learning.md)**: Importieren Sie Review-Regeln aus einer Markdown-Datei. Eingecheckte `CLAUDE.md`-, `AGENTS.md`- und `REVIEW.md`-Dateien liest bereits jedes Review.
- **[Fixes auf Anfrage](../reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this` liefert die Änderung als Vorschlag. Mit Claude Code kann ein Admin prism erlauben, sie auf den PR-Branch zu pushen.
- **[Team-Anmeldung](../setup.md#team-sign-in-and-shared-tokens-admins)**: Google-Anmeldung, Admin- und Mitgliederrollen, mit AES-256-GCM verschlüsselte Secrets und ein Audit-Log, wer was geändert hat.
- **[Ein Reviewer in der Sandbox](../reviews.md#why-its-trustworthy)**: schreibgeschützte Tools in einem eigenen Worktree pro Review, ohne Shell, ohne Netzwerk und ohne GitHub-Tokens.
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: Spielen Sie gespeicherte Reviews offline erneut ab, um eine Änderung zu messen, bevor Sie sie ausliefern.

---

## Unterstützte Modelle

prism ist das Gerüst; das Modell ist eine Einstellung. Der Verifier kann auf einem anderen Modell laufen, für eine zweite Meinung aus einer anderen Modellfamilie.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Claude-Code-Logo" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Anthropic-Logo" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="OpenAI-Logo" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Ollama-Logo" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="LiteLLM-Logo" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ jeder OpenAI-kompatible Endpunkt</kbd>
</p>

OpenAI-kompatibel heißt Azure OpenAI, OpenRouter, vLLM, LM Studio und Ähnliches; LiteLLM ergänzt Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek und weitere. Siehe [models.md](../models.md).

---

## Installation

Sie brauchen `git`, eine Postgres-Datenbank (Version 13 oder neuer) und einen Modellanbieter. prism erstellt bei der Einrichtung seine eigene GitHub App.

### macOS und Linux

Laden Sie das Archiv für Ihren Rechner aus dem **[neuesten Release](https://github.com/Sumit189/prism/releases/latest)** herunter:

| Rechner | Datei |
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

Oder bauen Sie es mit Go: `go build -o prism .`

### Docker

`docker-compose.yml` startet prism zusammen mit seinem Postgres:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### Erster Start

prism gibt einen Anmeldelink aus (`http://127.0.0.1:4517/?t=…`) und öffnet ihn. Das Onboarding fragt nach der Datenbank (falls Sie `-db` nicht übergeben haben) und Ihrer geschäftlichen E-Mail-Adresse, deren Konto der erste Admin wird. Danach führt es Sie durch die Fragen, wer sich anmelden darf, welches Modell genutzt wird (mit Live-Prüfung), die GitHub App von prism (in zwei Klicks auf GitHub erstellen und in den gewünschten Repositorys installieren) und welche Repositorys geprüft werden. Jeder Schritt lässt sich später unter Settings ändern.

Die vollständige Anleitung mit Flags, Umgebungsvariablen, dem geheimen Schlüssel, der Google-Anmeldung und Webhooks finden Sie in **[docs/setup.md](../setup.md)**. Wenn ein KI-Coding-Agent die Einrichtung für Sie übernehmen soll, siehe [deploy/local.md](../../deploy/local.md) oder, für einen Team-Server unter Ubuntu, [deploy/production.md](../../deploy/production.md).

---

## Preise und Lizenz

prism ist im Produktivbetrieb kostenlos nutzbar für:

- Einzelpersonen sowie Teams, in denen innerhalb beliebiger 30 Tage höchstens **5 Personen** Pull Requests in privaten Repositorys erstellt haben, die prism geprüft hat (Bots zählen nicht);
- das Review **öffentlicher Repositorys**;
- **gemeinnützige Organisationen** sowie Schulen und Hochschulen für Lehre oder Forschung.

**Teams und Unternehmen**, die darüber hinausgehen, benötigen eine kommerzielle Lizenz: [Kontakt aufnehmen](https://prismreview.dev/contact). Sie erhalten ein eigens für sie gebautes Paket, ohne die Fußzeile "Reviewed by prism", ohne den Hinweis zur kostenlosen Nutzung und ohne die anonymen Statistiken.

Es gibt keine Lizenzschlüssel, und die kostenlose Version enthält alle Funktionen. Sie sendet einmal täglich **anonyme Statistiken** (eine zufällige Installations-ID, die Version, das Betriebssystem sowie Bereiche für aktive PR-Autoren und private Repositorys; kein Code, keine Namen, keine Repositorys), in der öffentlichen Version immer aktiv: [was gesendet wird](../license.md#privacy-anonymous-stats) · [Datenschutz](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## Community und Support

- **Bugs und Feature-Wünsche:** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **Fragen und Ideen:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **Sicherheit:** Bitte melden Sie Schwachstellen vertraulich, wie in [SECURITY.md](../../SECURITY.md) beschrieben.
- **Kommerzielle Lizenz und Hilfe bei der Einrichtung:** [prismreview.dev/contact](https://prismreview.dev/contact).
- **Website:** [prismreview.dev](https://prismreview.dev).
- **Unterstützung zeigen:** Geben Sie diesem Repo einen [Stern](https://github.com/Sumit189/prism), um auf dem Laufenden zu bleiben.

---

## Entwicklung

Sie möchten beitragen oder prism aus dem Quellcode ausführen? Siehe [CONTRIBUTING.md](../../CONTRIBUTING.md): wie man baut und testet, und das Contributor License Agreement, dem jeder Pull Request zustimmt. Der [Entwicklerleitfaden](../guide.md) erklärt, wie der Code aufgebaut ist und welchen Weg ein Review durch ihn nimmt; die HTTP-API ist in [docs/api.md](../api.md) beschrieben, Releases in [docs/releasing.md](../releasing.md).

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="Mitwirkende an prism" />
</a>

## Lizenz

Der Quellcode von prism ist unter der [Business Source License 1.1](../../LICENSE) verfügbar (source-available). Jede Version wird vier Jahre nach ihrer Veröffentlichung zu Apache 2.0. Sie dürfen prism nicht als gehosteten Code-Review-Dienst für andere anbieten. Eine Zusammenfassung in einfachen Worten finden Sie in [docs/license.md](../license.md).
