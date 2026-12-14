<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="Étoiles GitHub" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="Dernière version" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="Licence : BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="Plateformes prises en charge : macOS et Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Lancer avec Docker" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="Site web : prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <b>Français</b> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>Ceci est une traduction ; seul le <a href="../../README.md">README en anglais</a> fait foi.</sub></p>

<h2 align="center">La revue de code qui apprend comment votre équipe travaille.</h2>

<p align="center">
  Un serveur de revue de code par IA, auto-hébergé, pour GitHub. Un second modèle tente de réfuter chaque constat avant qu'il n'atteigne votre pull request, et prism apprend les règles de votre équipe à chaque merge. Vos serveurs, n'importe quel modèle.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>Télécharger</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>Documentation</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>Site web →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="Un commentaire de prism sur une pull request GitHub : un constat vérifié de gravité élevée à la ligne 88 de retry.ts, avec une modification suggérée" width="960" />
</p>

## Fonctionnalités

<table>
<tr>
<td width="50%" valign="middle">

### Une revue pour chaque pull request

Commentez `@prismreview-app review` (le nom de votre GitHub App) sur une pull request, ou laissez prism relire chaque pull request à son ouverture et à chaque push. Une GitHub Action peut aussi lancer la revue et en attendre le résultat.

[Déclencheurs](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [Documentation →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="Saisie de @prismreview-app review dans un commentaire GitHub, puis activation des revues automatiques dans les paramètres de prism" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Un résumé dès le départ

Un seul commentaire sur la pull request, mis à jour au fil de la revue : le niveau de risque, ce qui a changé, les compteurs et les principaux constats vérifiés, avec un lien vers la revue complète dans l'application prism.

[Documentation →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="Le commentaire de synthèse de prism : risque élevé, 2 vérifiés, 1 réfuté par le vérificateur, et un tableau des constats vérifiés" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Des constats vérifiés

Une exécution du modèle relit la modification. Une seconde exécution, indépendante, tente de réfuter chaque constat en le confrontant au code, avec un autre modèle si vous le souhaitez. Les constats réfutés ne sont jamais publiés ; ceux qu'elle ne parvient pas à trancher attendent dans l'application qu'une personne les examine.

[Pourquoi on peut s'y fier](../reviews.md#why-its-trustworthy) · [Documentation →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="Le vérificateur examine trois constats : deux vérifiés, un réfuté et jamais publié" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Des correctifs prêts à committer

Les constats vérifiés s'affichent en ligne, sur les lignes concernées, avec une modification suggérée GitHub lorsqu'un correctif existe, pour que l'auteur puisse le committer en un clic.

[Documentation →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="Un commentaire en ligne de prism sur retry.ts:88 avec une modification suggérée, committée depuis GitHub" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Un chat qui vérifie le code

Répondez sur GitHub, mentionnez l'application ou ouvrez Chat dans l'application prism. prism relit le code avant de répondre : il maintient un constat en citant les lignes qui le prouvent, ou vous donne raison et résout le fil quand c'est le cas. Demandez-lui un correctif et il répond avec la modification.

[Interroger prism sur GitHub](../reviews.md#ask-prism-on-github) · [Documentation →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="Un développeur conteste un constat et prism répond avec la ligne de send.ts qui le prouve" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Apprend de chaque merge

Lorsqu'une pull request est mergée, prism demande dans le fil s'il faut conserver chaque leçon : 👍 la conserve, 👎 l'écarte, une réponse la corrige. Chaque nuit, la fonction dreaming range les règles de chaque dépôt d'après ce que votre équipe a fait de ses constats, avec aperçu et annulation possible.

[Documentation →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="Après le merge, prism demande Keep this lesson? et un pouce levé ajoute la règle aux apprentissages du dépôt" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Sait comment vos dépôts sont reliés

prism construit un graphe de code de chaque dépôt référencé, sans modèle, et relie les dépôts par les routes, les services, les topics et les paquets qu'ils partagent. Les revues indiquent qui dépend d'une modification, avec `file:line` dans chaque dépôt, et la Map montre l'ensemble.

[Documentation →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="Qui dépend de cette modification : une route de prism/billing appelée depuis prism/web et prism/android, avec fichier et ligne" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Sécurité et alertes

Le relecteur suit les données sensibles (`SENSITIVE`, `PII`, `SECRET`) jusqu'aux logs, aux services tiers et aux prompts. Les dépendances nouvelles ou mises à jour sont vérifiées auprès d'OSV.dev, avec la version corrigée, en indiquant si votre code appelle le paquet vulnérable. Les nouvelles alertes critiques et élevées sur la branche principale sont envoyées sur Slack et, si vous le souhaitez, dans une issue GitHub.

[Alertes](../guide.md#security-advisories) · [Documentation →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="Un constat de sécurité élevé et vérifié dans prism : axios 1.6.0 présente une vulnérabilité connue, corrigée en 1.7.4, avec le code qui l'appelle" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

Mentionnez `@prism review <PR link>` ou tapez `/prism review <PR link>`, et prism répond dans le fil une fois la revue terminée. C'est l'application Slack de votre propre équipe, créée en quelques clics, et Socket Mode fonctionne derrière un pare-feu. Les revues depuis Slack restent désactivées pour chaque dépôt jusqu'à ce qu'un administrateur les active.

[Documentation →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Demande à @prism de relire une pull request dans un canal Slack, et la réponse de prism dans le fil" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### N'importe quel modèle, vos serveurs

prism tourne sur votre machine, avec votre Postgres et votre propre GitHub App. Choisissez le modèle : un abonnement Claude Code, l'API Anthropic ou OpenAI, un modèle local gratuit dans Ollama, ou plus de 100 fournisseurs via LiteLLM. Votre code n'est envoyé qu'au modèle que vous choisissez.

[Modèles](../models.md) · [Gratuit avec un modèle local](https://prismreview.dev/docs/free-local-model) · [Installation →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="Vos serveurs. N'importe quel modèle. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**Également inclus :**

- **[Contrôle de merge](../reviews.md#what-you-get)** : un statut `prism` sur chaque commit relu. Configurez-le pour échouer en cas de constats élevés vérifiés et rendez-le obligatoire dans la protection de branche.
- **[Insights](https://prismreview.dev/features/insights)** : ce que prism a publié au cours des 90 derniers jours et ce qu'il en est advenu : vérifié, réfuté, publié ou ignoré, par catégorie et par dépôt.
- **[Budgets](../reviews.md#what-you-get)** : une limite mensuelle d'utilisation du modèle, avec les tokens et un coût estimé pour chaque exécution. Une fois la limite atteinte, le travail automatique attend le mois suivant.
- **[Schedules](../repositories.md)** : toutes les tâches de fond au même endroit, de l'analyse des alertes au dreaming nocturne, avec cron, fuseaux horaires et historique d'exécution.
- **[Explication visuelle](../reviews.md#what-you-get)** : des graphes avant/après de ce que modifie une pull request, un diagramme de séquence du flux modifié et une visionneuse de diff avec les constats en ligne.
- **[Revues incrémentales](../learning.md#your-decisions)** : un nouveau push ne relit que ce qui a changé, un rebase réutilise la revue précédente, et les verdicts sont conservés.
- **[Chat avec un dépôt](../repositories.md)** : demandez où une chose est gérée et obtenez des liens vers les lignes que prism a lues. Sur la Map, décrivez comment les services sont reliés et prism propose les liens.
- **[Vos propres règles](../learning.md)** : importez des règles de revue depuis un fichier markdown. Les fichiers `CLAUDE.md`, `AGENTS.md` et `REVIEW.md` présents dans le dépôt sont déjà lus à chaque revue.
- **[Correctifs à la demande](../reviews.md#ask-prism-on-github)** : `@prismreview-app please fix this` renvoie la modification sous forme de suggestion. Avec Claude Code, un administrateur peut autoriser prism à la pousser sur la branche de la PR.
- **[Connexion d'équipe](../setup.md#team-sign-in-and-shared-tokens-admins)** : connexion avec Google, rôles administrateur et membre, secrets chiffrés en AES-256-GCM et journal d'audit indiquant qui a modifié quoi.
- **[Un relecteur isolé](../reviews.md#why-its-trustworthy)** : des outils en lecture seule dans un worktree par revue, sans shell, sans réseau et sans tokens GitHub.
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)** : rejouez hors ligne des revues enregistrées pour mesurer l'effet d'une modification avant de la livrer.

---

## Modèles pris en charge

prism fournit le cadre d'exécution ; le modèle n'est qu'un paramètre. Le vérificateur peut tourner sur un autre modèle, pour un second avis venant d'une autre famille de modèles.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Logo Claude Code" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Logo Anthropic" width="16" valign="middle" /> API Anthropic</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="Logo OpenAI" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Logo Ollama" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="Logo LiteLLM" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ tout endpoint compatible OpenAI</kbd>
</p>

Compatible OpenAI désigne Azure OpenAI, OpenRouter, vLLM, LM Studio et équivalents ; LiteLLM ajoute Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek et bien d'autres. Voir [models.md](../models.md).

---

## Installation

Il vous faut `git`, une base de données Postgres (version 13 ou plus récente) et un fournisseur de modèles. prism crée sa propre GitHub App pendant la configuration.

### macOS et Linux

Téléchargez l'archive correspondant à votre machine depuis la **[dernière version](https://github.com/Sumit189/prism/releases/latest)** :

| Machine | Fichier |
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

Ou compilez-le avec Go : `go build -o prism .`

### Docker

`docker-compose.yml` lance prism et son Postgres ensemble :

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### Premier lancement

prism affiche un lien de connexion (`http://127.0.0.1:4517/?t=…`) et l'ouvre. L'assistant de démarrage demande la base de données (si vous n'avez pas passé `-db`) et votre e-mail professionnel, qui sera celui du premier administrateur. Il vous guide ensuite à travers qui peut se connecter, le modèle (avec une vérification en direct), la GitHub App de prism (créez-la sur GitHub en deux clics et installez-la sur les dépôts de votre choix) et les dépôts à relire. Chaque étape peut être modifiée plus tard dans Settings.

Le guide complet, avec les options, les variables d'environnement, la clé secrète, la connexion Google et les webhooks, se trouve dans **[docs/setup.md](../setup.md)**. Pour confier l'installation à un agent de codage IA, consultez [deploy/local.md](../../deploy/local.md) ou, pour un serveur d'équipe sous Ubuntu, [deploy/production.md](../../deploy/production.md).

---

## Tarifs et licence

prism est gratuit en production pour :

- les particuliers, et les équipes dans lesquelles au plus **5 personnes** ont créé des pull requests sur des dépôts privés relus par prism sur une période quelconque de 30 jours (les bots ne comptent pas) ;
- la revue de **dépôts publics** ;
- les **associations à but non lucratif**, ainsi que les écoles et universités pour l'enseignement ou la recherche.

**Les équipes et entreprises** qui dépassent ce cadre ont besoin d'une licence commerciale : [contactez-nous](https://prismreview.dev/contact). Elles reçoivent un paquet compilé pour elles, sans le pied de page "Reviewed by prism", sans le rappel d'usage gratuit et sans les statistiques anonymes.

Il n'y a pas de clé de licence, et la version gratuite inclut toutes les fonctionnalités. Elle envoie des **statistiques anonymes** une fois par jour (un identifiant d'installation aléatoire, la version, le système d'exploitation, et des fourchettes d'auteurs de PR actifs et de dépôts privés ; ni code, ni noms, ni dépôts), toujours activées dans la version publique : [ce qui est envoyé](../license.md#privacy-anonymous-stats) · [confidentialité](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## Communauté et support

- **Bugs et demandes de fonctionnalités :** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **Questions et idées :** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **Sécurité :** merci de signaler les vulnérabilités en privé, comme décrit dans [SECURITY.md](../../SECURITY.md).
- **Licence commerciale et aide à l'installation :** [prismreview.dev/contact](https://prismreview.dev/contact).
- **Site web :** [prismreview.dev](https://prismreview.dev).
- **Soutenir le projet :** ajoutez une [étoile](https://github.com/Sumit189/prism) à ce dépôt pour suivre son évolution.

---

## Développement

Vous voulez contribuer ou le lancer depuis les sources ? Consultez [CONTRIBUTING.md](../../CONTRIBUTING.md) : comment compiler et tester, et le Contributor License Agreement accepté par chaque pull request. Le [guide du développeur](../guide.md) explique l'organisation du code et le parcours d'une revue à travers celui-ci ; l'API HTTP est décrite dans [docs/api.md](../api.md), et les releases dans [docs/releasing.md](../releasing.md).

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="Contributeurs de prism" />
</a>

## Licence

Le code source de prism est disponible sous la [Business Source License 1.1](../../LICENSE). Chaque version passe sous Apache 2.0 quatre ans après sa publication. Vous ne pouvez pas proposer prism à des tiers sous forme de service hébergé de revue de code. Un résumé en termes simples se trouve dans [docs/license.md](../license.md).
