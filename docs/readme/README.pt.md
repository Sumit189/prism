<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="Estrelas no GitHub" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="Versão mais recente" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="Licença: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="Plataformas suportadas: macOS e Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Rodar com Docker" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="Site: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.es.md">Español</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <b>Português</b> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>Esta é uma tradução; o <a href="../../README.md">README em inglês</a> é a versão oficial.</sub></p>

<h2 align="center">Code review que aprende como o seu time constrói.</h2>

<p align="center">
  Um servidor de code review com IA, self-hosted, para o GitHub. Um segundo modelo tenta provar que cada apontamento está errado antes que ele chegue ao seu pull request, e o prism aprende as regras do seu time a cada merge. Seus servidores, qualquer modelo.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>Download</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>Documentação</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>Site →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="Um comentário do prism em um pull request do GitHub: um apontamento verificado de alta severidade na linha 88 de retry.ts, com uma sugestão de alteração" width="960" />
</p>

## Recursos

<table>
<tr>
<td width="50%" valign="middle">

### Revise todo pull request

Comente `@prismreview-app review` (o nome do seu GitHub App) em um pull request, ou deixe o prism revisar todo pull request quando ele é aberto e a cada push. Uma GitHub Action também pode iniciar a revisão e esperar pelo resultado.

[Gatilhos](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [Documentação →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="Digitando @prismreview-app review em um comentário do GitHub e, em seguida, ativando as revisões automáticas nas configurações do prism" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Um resumo logo de cara

Um único comentário no pull request, editado no lugar enquanto a revisão roda: o risco, o que mudou, as contagens e os principais apontamentos verificados, com um link para a revisão completa no app do prism.

[Documentação →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="O comentário de resumo do prism: risco alto, 2 verificados, 1 refutado pelo verificador e uma tabela de apontamentos verificados" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Apontamentos verificados

Uma execução do modelo revisa a mudança. Uma segunda execução, independente, tenta refutar cada apontamento contra o código, em outro modelo se você quiser. Apontamentos refutados nunca são publicados; os que ela não consegue decidir ficam esperando no app por uma pessoa.

[Por que é confiável](../reviews.md#why-its-trustworthy) · [Documentação →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="O verificador confere três apontamentos: dois verificados, um refutado e nunca publicado" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Correções prontas para commit

Os apontamentos verificados aparecem inline, nas linhas a que se referem, com uma sugestão de alteração do GitHub quando há uma correção, para que o autor possa fazer o commit com um clique.

[Documentação →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="Um comentário inline do prism em retry.ts:88 com uma sugestão de alteração, commitada pelo GitHub" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Um chat que confere o código

Responda no GitHub, mencione o app ou abra o Chat no app do prism. O prism lê o código de novo antes de responder: mantém um apontamento mostrando as linhas que o comprovam, ou concorda e resolve a thread quando você tem razão. Peça uma correção e ele responde com a alteração.

[Pergunte ao prism no GitHub](../reviews.md#ask-prism-on-github) · [Documentação →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="Um desenvolvedor contesta um apontamento e o prism responde com a linha de send.ts que o comprova" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Aprende com cada merge

Quando um pull request passa por merge, o prism pergunta na thread se deve manter cada lição: 👍 mantém, 👎 descarta, uma resposta corrige. Toda noite, o dreaming organiza as regras de cada repositório com base no que o seu time fez com os apontamentos, com pré-visualização e desfazer.

[Documentação →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="Depois do merge, o prism pergunta se deve manter a lição, e um joinha adiciona a regra aos aprendizados do repositório" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Sabe como seus repositórios se conectam

O prism monta um grafo de código de cada repositório listado, sem usar modelo, e liga os repositórios pelas rotas, serviços, tópicos e pacotes que eles compartilham. As revisões mostram quem depende de uma mudança, com `file:line` em cada repositório, e o Map mostra tudo isso.

[Documentação →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="Quem depende desta mudança: uma rota em prism/billing chamada a partir de prism/web e prism/android, com arquivo e linha" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Segurança e alertas

O revisor acompanha dados sensíveis (`SENSITIVE`, `PII`, `SECRET`) até logs, terceiros e prompts. Dependências novas e atualizadas são conferidas no OSV.dev, com a versão corrigida e a indicação de se o seu código chama o pacote vulnerável. Novos alertas críticos e altos na branch principal vão para o Slack e, se você quiser, para uma issue no GitHub.

[Alertas](../guide.md#security-advisories) · [Documentação →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="Um apontamento de segurança alto verificado no prism: o axios 1.6.0 tem uma vulnerabilidade conhecida, corrigida na 1.7.4, com o código que o chama" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

Mencione `@prism review <PR link>` ou digite `/prism review <PR link>`, e o prism responde na thread quando a revisão terminar. É o app de Slack do seu próprio time, criado em poucos cliques, e o Socket Mode funciona atrás de um firewall. Revisões pelo Slack ficam desligadas em cada repositório até que um admin as ative.

[Documentação →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Pedindo ao @prism para revisar um pull request em um canal do Slack, e a resposta do prism na thread" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Qualquer modelo, seus servidores

O prism roda na sua máquina, com o seu Postgres e o seu próprio GitHub App. Escolha o modelo: uma assinatura do Claude Code, a API da Anthropic ou da OpenAI, um modelo local gratuito no Ollama ou mais de 100 provedores via LiteLLM. Seu código é enviado apenas para o modelo que você escolher.

[Modelos](../models.md) · [Grátis com um modelo local](https://prismreview.dev/docs/free-local-model) · [Configuração →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="Seus servidores. Qualquer modelo. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**Também incluído:**

- **[Merge gate](../reviews.md#what-you-get)**: um status `prism` em cada commit revisado. Configure-o para falhar com apontamentos altos verificados e torne-o obrigatório na proteção de branch.
- **[Insights](https://prismreview.dev/features/insights)**: o que o prism publicou nos últimos 90 dias e o que aconteceu com isso: verificado, refutado, publicado e descartado, por categoria e por repositório.
- **[Orçamentos](../reviews.md#what-you-get)**: um limite mensal de uso de modelo, com tokens e um custo estimado para cada execução. Ao atingir o limite, o trabalho automático espera até o mês seguinte.
- **[Schedules](../repositories.md)**: todos os jobs em segundo plano em um só lugar, da varredura de alertas ao dreaming noturno, com cron, fusos horários e histórico de execuções.
- **[Explicação visual](../reviews.md#what-you-get)**: grafos de antes e depois do que um pull request muda, um diagrama de sequência do fluxo alterado e um visualizador de diff com os apontamentos inline.
- **[Revisões incrementais](../learning.md#your-decisions)**: um novo push revisa só o que mudou, um rebase reaproveita a revisão anterior e os vereditos são mantidos.
- **[Chat com um repositório](../repositories.md)**: pergunte onde algo é tratado e receba links para as linhas que o prism leu. No Map, descreva como os serviços se conectam e o prism propõe as ligações.
- **[Traga suas diretrizes](../learning.md)**: importe regras de revisão de um arquivo markdown. Arquivos `CLAUDE.md`, `AGENTS.md` e `REVIEW.md` commitados já são lidos por todas as revisões.
- **[Correções sob demanda](../reviews.md#ask-prism-on-github)**: `@prismreview-app please fix this` traz a alteração como sugestão. Com o Claude Code, um admin pode permitir que o prism faça push dela na branch do PR.
- **[Login do time](../setup.md#team-sign-in-and-shared-tokens-admins)**: login com Google, papéis de admin e membro, segredos criptografados com AES-256-GCM e um log de auditoria de quem mudou o quê.
- **[Um revisor em sandbox](../reviews.md#why-its-trustworthy)**: ferramentas somente leitura em uma worktree por revisão, sem shell, sem rede e sem tokens do GitHub.
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: reexecute revisões salvas offline para medir uma mudança antes de lançá-la.

---

## Modelos suportados

O prism é o harness; o modelo é uma configuração. O verificador pode rodar em um modelo diferente, para ter uma segunda opinião de outra família de modelos.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Logo do Claude Code" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Logo da Anthropic" width="16" valign="middle" /> Anthropic API</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="Logo da OpenAI" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Logo do Ollama" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="Logo do LiteLLM" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ qualquer endpoint compatível com OpenAI</kbd>
</p>

Compatível com OpenAI significa Azure OpenAI, OpenRouter, vLLM, LM Studio e similares; o LiteLLM adiciona Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek e outros. Veja [models.md](../models.md).

---

## Instalação

Você precisa de `git`, um banco de dados Postgres (versão 13 ou mais recente) e um provedor de modelo. O prism cria o próprio GitHub App durante a configuração.

### macOS e Linux

Baixe o arquivo para a sua máquina na **[versão mais recente](https://github.com/Sumit189/prism/releases/latest)**:

| Máquina | Arquivo |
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

Ou compile com Go: `go build -o prism .`

### Docker

O `docker-compose.yml` roda o prism e o Postgres dele juntos:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### Primeira execução

O prism imprime um link de login (`http://127.0.0.1:4517/?t=…`) e o abre. O onboarding pede o banco de dados (se você não passou `-db`) e o seu e-mail de trabalho, que vira o primeiro admin. Depois ele guia você por quem pode fazer login, o modelo (com uma checagem ao vivo), o GitHub App do prism (crie no GitHub em dois cliques e instale nos repositórios que escolher) e os repositórios a revisar. Cada passo pode ser alterado depois em Settings.

O guia completo, com flags, variáveis de ambiente, a chave secreta, login com Google e webhooks, está em **[docs/setup.md](../setup.md)**. Para que um agente de código com IA faça a configuração por você, veja [deploy/local.md](../../deploy/local.md) ou, para um servidor de time no Ubuntu, [deploy/production.md](../../deploy/production.md).

---

## Preços e licença

O prism é gratuito para uso em produção por:

- pessoas físicas e times em que no máximo **5 pessoas** foram autoras de pull requests em repositórios privados revisados pelo prism em qualquer período de 30 dias (bots não contam);
- revisão de **repositórios públicos**;
- **organizações sem fins lucrativos**, além de escolas e universidades para ensino ou pesquisa.

**Times e empresas** além disso precisam de uma licença comercial: [fale conosco](https://prismreview.dev/contact). Eles recebem um pacote feito para eles, sem o rodapé "Reviewed by prism", sem o lembrete de uso gratuito e sem as estatísticas anônimas.

Não há chaves de licença, e a versão gratuita tem todos os recursos. Ela envia **estatísticas anônimas** uma vez por dia (um ID de instalação aleatório, a versão, o sistema operacional e faixas de autores de PR ativos e de repositórios privados; nada de código, nomes ou repositórios), sempre ativas na versão pública: [o que é enviado](../license.md#privacy-anonymous-stats) · [privacidade](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## Comunidade e suporte

- **Bugs e pedidos de recursos:** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **Dúvidas e ideias:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **Segurança:** reporte vulnerabilidades de forma privada, como descrito em [SECURITY.md](../../SECURITY.md).
- **Licença comercial e ajuda com a configuração:** [prismreview.dev/contact](https://prismreview.dev/contact).
- **Site:** [prismreview.dev](https://prismreview.dev).
- **Mostre seu apoio:** dê uma [estrela](https://github.com/Sumit189/prism) neste repositório para acompanhar.

---

## Desenvolvimento

Quer contribuir ou rodar a partir do código-fonte? Veja o [CONTRIBUTING.md](../../CONTRIBUTING.md): como compilar e testar, e o Contributor License Agreement com o qual todo pull request concorda. O [guia do desenvolvedor](../guide.md) explica como o código está organizado e o caminho que uma revisão percorre nele; a API HTTP está em [docs/api.md](../api.md), e os releases em [docs/releasing.md](../releasing.md).

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="Contribuidores do prism" />
</a>

## Licença

O prism tem código-fonte disponível sob a [Business Source License 1.1](../../LICENSE). Cada versão passa a ser Apache 2.0 quatro anos após a publicação. Você não pode oferecer o prism a terceiros como um serviço hospedado de code review. Um resumo em linguagem simples está em [docs/license.md](../license.md).
