<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub stars" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="नवीनतम release" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="लाइसेंस: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="समर्थित प्लेटफ़ॉर्म: macOS और Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Docker के साथ चलाएँ" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="वेबसाइट: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <b>हिन्दी</b></sub>
</p>

<p align="center"><sub>यह एक अनुवाद है; आधिकारिक संस्करण <a href="../../README.md">अंग्रेज़ी README</a> है।</sub></p>

<h2 align="center">ऐसा code review जो सीखता है कि आपकी टीम कैसे काम करती है।</h2>

<p align="center">
  GitHub के लिए एक self-hosted AI code review सर्वर। हर finding आपके pull request तक पहुँचने से पहले, एक दूसरा model उसे गलत साबित करने की कोशिश करता है, और prism हर merge से आपकी टीम के नियम सीखता है। आपके सर्वर, कोई भी model।
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>डाउनलोड</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>Docs</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>वेबसाइट →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="GitHub pull request पर prism का comment: retry.ts की लाइन 88 पर एक verified high-severity finding, सुझाए गए बदलाव के साथ" width="960" />
</p>

## फ़ीचर्स

<table>
<tr>
<td width="50%" valign="middle">

### हर Pull Request का Review

किसी pull request पर `@prismreview-app review` (आपके GitHub App का नाम) comment करें, या prism को हर pull request खुलने पर और हर push पर review करने दें। GitHub Action से भी review शुरू किया जा सकता है और उसके नतीजे का इंतज़ार किया जा सकता है।

[Triggers](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [Docs →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="GitHub comment में @prismreview-app review टाइप करना, फिर prism की settings में automatic reviews चालू करना" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### सबसे पहले एक सारांश

Pull request पर एक ही comment, जो review चलते समय उसी जगह अपडेट होता रहता है: जोखिम, क्या बदला, गिनती और सबसे अहम verified findings, साथ में prism के app में पूरे review का लिंक।

[Docs →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="prism का सारांश comment: जोखिम high, 2 verified, 1 verifier द्वारा refuted, और verified findings की एक तालिका" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Verified Findings

Model का एक run बदलाव का review करता है। एक दूसरा, स्वतंत्र run हर finding को code से मिलाकर उसे गलत साबित करने की कोशिश करता है, चाहें तो किसी दूसरे model पर। Refute हुई findings कभी पोस्ट नहीं होतीं; जिनका फ़ैसला नहीं हो पाता, वे app में किसी इंसान का इंतज़ार करती हैं।

[यह भरोसेमंद क्यों है](../reviews.md#why-its-trustworthy) · [Docs →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="Verifier तीन findings जाँचता है: दो verified, एक refuted और कभी पोस्ट नहीं हुई" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### ऐसे Fix जिन्हें आप Commit कर सकें

Verified findings उन्हीं लाइनों पर inline आती हैं जिनके बारे में वे हैं, और जब कोई fix हो तो GitHub के suggested change के साथ, ताकि author एक क्लिक में उसे commit कर सके।

[Docs →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="retry.ts:88 पर prism का एक inline comment, suggested change के साथ, जिसे GitHub से commit किया गया" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### ऐसा Chat जो Code जाँचता है

GitHub पर reply करें, app को mention करें, या prism के app में Chat खोलें। जवाब देने से पहले prism code को फिर से पढ़ता है: या तो वह finding पर कायम रहता है और उसे साबित करने वाली लाइनें दिखाता है, या आपके सही होने पर सहमत होकर thread resolve कर देता है। Fix माँगें तो वह बदलाव के साथ जवाब देता है।

[GitHub पर prism से पूछें](../reviews.md#ask-prism-on-github) · [Docs →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="एक developer किसी finding पर आपत्ति करता है और prism send.ts की वह लाइन दिखाकर जवाब देता है जो उसे साबित करती है" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### हर Merge से सीखता है

जब कोई pull request merge होता है, तो prism thread में पूछता है कि हर lesson रखना है या नहीं: 👍 उसे रखता है, 👎 हटा देता है, और reply उसे सुधार देता है। हर रात dreaming आपकी टीम ने findings के साथ जो किया उसके आधार पर हर repository के नियम व्यवस्थित करता है, preview और undo के साथ।

[Docs →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="Merge के बाद prism पूछता है कि यह lesson रखें या नहीं, और thumbs-up नियम को repository की learnings में जोड़ देता है" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### जानता है कि आपकी Repositories कैसे जुड़ी हैं

prism हर सूचीबद्ध repository का code graph बनाता है, बिना किसी model के, और repositories को उन routes, services, topics और packages के ज़रिए जोड़ता है जो उनमें साझा हैं। Reviews बताते हैं कि किसी बदलाव पर कौन निर्भर है, हर repository में `file:line` के साथ, और Map यह सब दिखाता है।

[Docs →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="इस बदलाव पर कौन निर्भर है: prism/billing का एक route जिसे prism/web और prism/android से कॉल किया जाता है, फ़ाइल और लाइन के साथ" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### सुरक्षा और Advisories

Reviewer संवेदनशील डेटा (`SENSITIVE`, `PII`, `SECRET`) को logs, third parties और prompts तक ट्रैक करता है। नई और अपग्रेड की गई dependencies को OSV.dev पर जाँचा जाता है, fixed version के साथ और यह बताते हुए कि आपका code vulnerable package को कॉल करता है या नहीं। Main branch पर नई critical और high advisories Slack पर जाती हैं और, चाहें तो, GitHub issue के रूप में भी।

[Advisories](../guide.md#security-advisories) · [Docs →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="prism में एक verified high security finding: axios 1.6.0 में एक ज्ञात vulnerability है, जो 1.7.4 में fix हुई, साथ में उसे कॉल करने वाला code" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

`@prism review <PR link>` mention करें या `/prism review <PR link>` टाइप करें, और review पूरा होने पर prism thread में जवाब देता है। यह आपकी टीम का अपना Slack app है, जो कुछ ही क्लिक में बन जाता है, और Socket Mode firewall के पीछे भी काम करता है। Slack से reviews हर repository के लिए तब तक बंद रहते हैं जब तक कोई admin उन्हें चालू न करे।

[Docs →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Slack channel में @prism से एक pull request का review करने को कहना, और thread में prism का जवाब" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### कोई भी Model, आपके सर्वर

prism आपकी मशीन पर चलता है, आपके Postgres और आपके अपने GitHub App के साथ। Model चुनें: Claude Code subscription, Anthropic या OpenAI API, Ollama में कोई मुफ़्त local model, या LiteLLM के ज़रिए 100+ providers। आपका code सिर्फ़ उसी model को भेजा जाता है जिसे आप चुनते हैं।

[Models](../models.md) · [Local model के साथ मुफ़्त](https://prismreview.dev/docs/free-local-model) · [Setup →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="आपके सर्वर। कोई भी model। Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**साथ में यह भी:**

- **[Merge gate](../reviews.md#what-you-get)**: हर reviewed commit पर एक `prism` status। Verified high findings पर इसे fail होने के लिए सेट करें और branch protection में इसे ज़रूरी बना दें।
- **[Insights](https://prismreview.dev/features/insights)**: पिछले 90 दिनों में prism ने क्या पोस्ट किया और उसका क्या हुआ: verified, refuted, posted और dismissed, हर category और repository के हिसाब से।
- **[Budgets](../reviews.md#what-you-get)**: model इस्तेमाल पर एक मासिक सीमा, हर run के tokens और अनुमानित लागत के साथ। सीमा पूरी होने पर automatic काम अगले महीने तक रुका रहता है।
- **[Schedules](../repositories.md)**: सारे background jobs एक जगह, advisory scan से लेकर रात के dreaming तक, cron, time zones और run history के साथ।
- **[Visual explainer](../reviews.md#what-you-get)**: pull request जो बदलता है उसके पहले और बाद के graphs, बदले हुए flow का sequence diagram, और inline findings वाला diff viewer।
- **[Incremental re-reviews](../learning.md#your-decisions)**: नया push सिर्फ़ बदले हुए हिस्से का review करता है, rebase पिछले review को दोबारा इस्तेमाल करता है, और verdicts आगे बने रहते हैं।
- **[Repository से chat](../repositories.md)**: पूछें कि कोई चीज़ कहाँ handle होती है और उन लाइनों के लिंक पाएँ जो prism ने पढ़ीं। Map पर बताएँ कि services कैसे जुड़ी हैं, और prism links सुझाता है।
- **[अपनी guidelines लाएँ](../learning.md)**: किसी markdown फ़ाइल से review नियम import करें। Commit की गई `CLAUDE.md`, `AGENTS.md` और `REVIEW.md` फ़ाइलें हर review पहले से ही पढ़ता है।
- **[माँगने पर fix](../reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this` से बदलाव suggestion के रूप में मिलता है। Claude Code के साथ, admin prism को उसे PR branch पर push करने की अनुमति दे सकता है।
- **[Team sign-in](../setup.md#team-sign-in-and-shared-tokens-admins)**: Google sign-in, admin और member roles, AES-256-GCM से encrypted secrets, और किसने क्या बदला इसका audit log।
- **[Sandbox में चलने वाला reviewer](../reviews.md#why-its-trustworthy)**: हर review के लिए एक worktree में read-only tools, बिना shell, बिना network और बिना GitHub tokens के।
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: saved reviews को offline दोबारा चलाकर किसी बदलाव को ship करने से पहले मापें।

---

## समर्थित Models

prism harness है; model एक setting है। Verifier किसी दूसरे model पर चल सकता है, ताकि किसी दूसरी model family से second opinion मिले।

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Claude Code लोगो" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Anthropic लोगो" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="OpenAI लोगो" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Ollama लोगो" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="LiteLLM लोगो" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ कोई भी OpenAI-compatible endpoint</kbd>
</p>

OpenAI-compatible का मतलब है Azure OpenAI, OpenRouter, vLLM, LM Studio और ऐसे ही दूसरे; LiteLLM इनके अलावा Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek और भी बहुत कुछ जोड़ता है। देखें [models.md](../models.md)।

---

## इंस्टॉल

आपको `git`, एक Postgres डेटाबेस (13 या नया) और एक model provider चाहिए। prism setup के दौरान अपना GitHub App खुद बनाता है।

### macOS और Linux

अपनी मशीन के लिए archive **[latest release](https://github.com/Sumit189/prism/releases/latest)** से डाउनलोड करें:

| मशीन | फ़ाइल |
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

या Go से build करें: `go build -o prism .`

### Docker

`docker-compose.yml` prism और उसके Postgres को एक साथ चलाता है:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### पहली बार चलाना

prism एक sign-in लिंक (`http://127.0.0.1:4517/?t=…`) प्रिंट करता है और उसे खोल देता है। Onboarding में डेटाबेस पूछा जाता है (अगर आपने `-db` नहीं दिया) और आपका work email, जो पहला admin बनता है। फिर यह आपको हर चरण से ले जाता है: कौन sign in कर सकता है, model (live check के साथ), prism का GitHub App (GitHub पर दो क्लिक में बनाएँ और अपनी चुनी हुई repositories पर install करें) और review के लिए repositories। हर चरण बाद में Settings में बदला जा सकता है।

Flags, environment variables, secret key, Google sign-in और webhooks के साथ पूरी गाइड **[docs/setup.md](../setup.md)** में है। अगर आप चाहते हैं कि कोई AI coding agent आपके लिए setup कर दे, तो [deploy/local.md](../../deploy/local.md) देखें, या Ubuntu पर team server के लिए [deploy/production.md](../../deploy/production.md)।

---

## कीमत और लाइसेंस

prism production में इनके लिए मुफ़्त है:

- व्यक्ति, और ऐसी टीमें जिनमें किसी भी 30 दिनों में prism द्वारा review की गई private repositories में ज़्यादा से ज़्यादा **5 लोगों** ने pull requests बनाए हों (bots नहीं गिने जाते);
- **public repositories** का review;
- **non-profits**, और पढ़ाई या रिसर्च के लिए स्कूल और विश्वविद्यालय।

इससे आगे की **टीमों और कंपनियों** को commercial license चाहिए: [हमसे संपर्क करें](https://prismreview.dev/contact)। उन्हें उनके लिए बनाया गया package मिलता है, जिसमें "Reviewed by prism" footer, free-use reminder और anonymous stats हटा दिए जाते हैं।

कोई license key नहीं है, और free build में हर फ़ीचर है। यह दिन में एक बार **anonymous stats** भेजता है (एक random install ID, version, OS, और active PR authors व private repositories की रेंज; कोई code, नाम या repositories नहीं), जो public build में हमेशा चालू रहते हैं: [क्या भेजा जाता है](../license.md#privacy-anonymous-stats) · [privacy](https://prismreview.dev/legal/privacy#anonymous-stats)।

---

## कम्युनिटी और सपोर्ट

- **Bugs और feature requests:** [GitHub Issues](https://github.com/Sumit189/prism/issues)।
- **सवाल और आइडिया:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions)।
- **सुरक्षा:** कृपया vulnerabilities की रिपोर्ट निजी तौर पर करें, जैसा [SECURITY.md](../../SECURITY.md) में बताया गया है।
- **Commercial license और setup में मदद:** [prismreview.dev/contact](https://prismreview.dev/contact)।
- **वेबसाइट:** [prismreview.dev](https://prismreview.dev)।
- **सपोर्ट दिखाएँ:** अपडेट पाते रहने के लिए इस repo को [star](https://github.com/Sumit189/prism) करें।

---

## Development

योगदान करना चाहते हैं या source से चलाना चाहते हैं? [CONTRIBUTING.md](../../CONTRIBUTING.md) देखें: build और test कैसे करें, और वह Contributor License Agreement जिससे हर pull request सहमत होता है। [Developer guide](../guide.md) बताती है कि code कैसे व्यवस्थित है और एक review उसमें से कैसे गुज़रता है; HTTP API [docs/api.md](../api.md) में है, और releases [docs/releasing.md](../releasing.md) में।

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="prism के contributors" />
</a>

## लाइसेंस

prism [Business Source License 1.1](../../LICENSE) के तहत source-available है। हर version प्रकाशित होने के चार साल बाद Apache 2.0 बन जाता है। आप prism को दूसरों को hosted code-review service के रूप में नहीं दे सकते। आसान शब्दों में सारांश [docs/license.md](../license.md) में है।
