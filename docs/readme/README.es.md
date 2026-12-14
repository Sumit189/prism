<h1 align="center">
  <a href="https://prismreview.dev"><img src="../assets/prism-icon.png" alt="prism" width="64" valign="middle" /></a> prism
</h1>

<p align="center">
  <a href="https://github.com/Sumit189/prism"><img src="https://img.shields.io/github/stars/Sumit189/prism?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="Estrellas en GitHub" /></a>
  <a href="https://github.com/Sumit189/prism/releases/latest"><img src="https://img.shields.io/github/v/release/Sumit189/prism?style=flat&amp;color=08C&amp;label=release" alt="Última versión" /></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/license-BUSL--1.1-08C?style=flat" alt="Licencia: BUSL-1.1" /></a>
  <img src="https://img.shields.io/badge/macOS%20%7C%20Linux-4493F8?style=flat-square" alt="Plataformas compatibles: macOS y Linux" />
  <a href="#docker"><img src="https://img.shields.io/badge/Docker-2496ED?logo=docker&amp;logoColor=white" alt="Ejecutar con Docker" /></a>
  <a href="https://prismreview.dev"><img src="https://img.shields.io/badge/prismreview.dev-111111?style=flat" alt="Sitio web: prismreview.dev" /></a>
</p>

<p align="center">
  <sub><a href="../../README.md">English</a> · <a href="README.zh-CN.md">中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <b>Español</b> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.hi.md">हिन्दी</a></sub>
</p>

<p align="center"><sub>Esta es una traducción; la versión de referencia es el <a href="../../README.md">README en inglés</a>.</sub></p>

<h2 align="center">Revisión de código que aprende cómo trabaja tu equipo.</h2>

<p align="center">
  Un servidor autoalojado de revisión de código con IA para GitHub. Un segundo modelo intenta refutar cada hallazgo antes de que llegue a tu pull request, y prism aprende las reglas de tu equipo con cada merge. Tus servidores, cualquier modelo.
</p>

<h3 align="center"><a href="https://github.com/Sumit189/prism/releases/latest"><ins>Descargar</ins></a> &nbsp;·&nbsp; <a href="../setup.md"><ins>Documentación</ins></a> &nbsp;·&nbsp; <a href="https://prismreview.dev"><ins>Sitio web →</ins></a></h3>

<p align="center">
  <img src="../assets/readme-hero.jpg" alt="Un comentario de prism en una pull request de GitHub: un hallazgo verificado de gravedad alta en la línea 88 de retry.ts con un cambio sugerido" width="960" />
</p>

## Funciones

<table>
<tr>
<td width="50%" valign="middle">

### Revisa cada pull request

Comenta `@prismreview-app review` (el nombre de tu GitHub App) en una pull request, o deja que prism revise cada pull request cuando se abre y con cada push. Una GitHub Action también puede lanzar la revisión y esperar el resultado.

[Disparadores](../setup.md#triggers) · [GitHub Action](../../examples/prism-action.yml) · [Documentación →](../setup.md)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/trigger.webp" type="image/webp"><img src="../assets/readme-features/trigger.poster.jpg" alt="Se escribe @prismreview-app review en un comentario de GitHub y luego se activan las revisiones automáticas en la configuración de prism" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Un resumen desde el principio

Un único comentario en la pull request, que se edita sobre la marcha mientras avanza la revisión: el riesgo, qué ha cambiado, los recuentos y los principales hallazgos verificados, con un enlace a la revisión completa en la app de prism.

[Documentación →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/summary.webp" type="image/webp"><img src="../assets/readme-features/summary.poster.jpg" alt="El comentario de resumen de prism: riesgo alto, 2 verificados, 1 refutado por el verificador y una tabla de hallazgos verificados" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Hallazgos verificados

Una ejecución del modelo revisa el cambio. Una segunda ejecución, independiente, intenta refutar cada hallazgo contrastándolo con el código, con otro modelo si quieres. Los hallazgos refutados nunca se publican; los que no puede resolver esperan en la app a que los revise una persona.

[Por qué es fiable](../reviews.md#why-its-trustworthy) · [Documentación →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#why-its-trustworthy"><picture><source srcset="../assets/readme-features/verified.webp" type="image/webp"><img src="../assets/readme-features/verified.poster.jpg" alt="El verificador comprueba tres hallazgos: dos verificados y uno refutado que nunca se publica" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Correcciones listas para hacer commit

Los hallazgos verificados aparecen en línea, junto a las líneas a las que se refieren, con un cambio sugerido de GitHub cuando hay una corrección, para que el autor pueda hacer commit con un solo clic.

[Documentación →](../reviews.md#what-you-get)

</td>
<td width="50%">
  <a href="../reviews.md#what-you-get"><picture><source srcset="../assets/readme-features/suggested-fix.webp" type="image/webp"><img src="../assets/readme-features/suggested-fix.poster.jpg" alt="Un comentario en línea de prism en retry.ts:88 con un cambio sugerido, aplicado como commit desde GitHub" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Un chat que comprueba el código

Responde en GitHub, menciona la app o abre Chat en la app de prism. prism vuelve a leer el código antes de contestar: mantiene un hallazgo y señala las líneas que lo demuestran, o te da la razón y resuelve el hilo cuando la tienes. Pídele una corrección y te responde con el cambio.

[Pregúntale a prism en GitHub](../reviews.md#ask-prism-on-github) · [Documentación →](../reviews.md)

</td>
<td width="50%">
  <a href="../reviews.md#ask-prism-on-github"><picture><source srcset="../assets/readme-features/chat.webp" type="image/webp"><img src="../assets/readme-features/chat.poster.jpg" alt="Un desarrollador cuestiona un hallazgo y prism responde con la línea de send.ts que lo demuestra" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Aprende de cada merge

Cuando se fusiona una pull request, prism pregunta en el hilo si debe conservar cada lección: 👍 la conserva, 👎 la descarta y una respuesta la corrige. Cada noche, la función dreaming ordena las reglas de cada repositorio a partir de lo que tu equipo hizo con sus hallazgos, con vista previa y opción de deshacer.

[Documentación →](../learning.md)

</td>
<td width="50%">
  <a href="../learning.md"><picture><source srcset="../assets/readme-features/learn.webp" type="image/webp"><img src="../assets/readme-features/learn.poster.jpg" alt="Tras el merge, prism pregunta Keep this lesson? y un pulgar arriba añade la regla a los aprendizajes del repositorio" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Sabe cómo se conectan tus repositorios

prism construye un grafo de código de cada repositorio de la lista, sin usar ningún modelo, y enlaza los repositorios a través de las rutas, los servicios, los topics y los paquetes que comparten. Las revisiones indican quién depende de un cambio, con `file:line` en cada repositorio, y el Map lo muestra todo.

[Documentación →](../repositories.md)

</td>
<td width="50%">
  <a href="../repositories.md"><picture><source srcset="../assets/readme-features/map.webp" type="image/webp"><img src="../assets/readme-features/map.poster.jpg" alt="Quién depende de este cambio: una ruta de prism/billing llamada desde prism/web y prism/android, con archivo y línea" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Seguridad y avisos

El revisor sigue los datos sensibles (`SENSITIVE`, `PII`, `SECRET`) hasta los logs, los servicios de terceros y los prompts. Las dependencias nuevas y actualizadas se comprueban en OSV.dev, con la versión que corrige el fallo y si tu código llama al paquete vulnerable. Los nuevos avisos críticos y altos en la rama principal se envían a Slack y, si quieres, a un issue de GitHub.

[Avisos](../guide.md#security-advisories) · [Documentación →](../repositories.md)

</td>
<td width="50%">
  <a href="../guide.md#security-advisories"><picture><source srcset="../assets/readme-features/security.webp" type="image/webp"><img src="../assets/readme-features/security.poster.jpg" alt="Un hallazgo de seguridad alto verificado en prism: axios 1.6.0 tiene una vulnerabilidad conocida, corregida en 1.7.4, junto con el código que lo llama" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Slack

Menciona `@prism review <PR link>` o escribe `/prism review <PR link>`, y prism responde en el hilo cuando termina la revisión. Es la propia app de Slack de tu equipo, creada en unos pocos clics, y Socket Mode funciona detrás de un firewall. Las revisiones desde Slack están desactivadas en cada repositorio hasta que un administrador las activa.

[Documentación →](../setup.md#triggers)

</td>
<td width="50%">
  <a href="../setup.md#triggers"><picture><source srcset="../assets/readme-features/slack.webp" type="image/webp"><img src="../assets/readme-features/slack.poster.jpg" alt="Se pide a @prism que revise una pull request en un canal de Slack, y prism responde en el hilo" width="100%" /></picture></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Cualquier modelo, tus servidores

prism se ejecuta en tu máquina, con tu Postgres y tu propia GitHub App. Tú eliges el modelo: una suscripción a Claude Code, la API de Anthropic o de OpenAI, un modelo local gratuito en Ollama o más de 100 proveedores a través de LiteLLM. Tu código solo se envía al modelo que elijas.

[Modelos](../models.md) · [Gratis con un modelo local](https://prismreview.dev/docs/free-local-model) · [Instalación →](../setup.md)

</td>
<td width="50%">
  <a href="../models.md"><picture><source srcset="../assets/readme-features/any-model.webp" type="image/webp"><img src="../assets/readme-features/any-model.poster.jpg" alt="Tus servidores. Cualquier modelo. Claude Code, Anthropic, OpenAI, Ollama, LiteLLM" width="100%" /></picture></a>
</td>
</tr>
</table>

**Además incluye:**

- **[Control de merge](../reviews.md#what-you-get)**: un estado `prism` en cada commit revisado. Configúralo para que falle ante hallazgos altos verificados y hazlo obligatorio en la protección de ramas.
- **[Insights](https://prismreview.dev/features/insights)**: lo que prism ha publicado en los últimos 90 días y qué pasó después: verificado, refutado, publicado y descartado, por categoría y repositorio.
- **[Presupuestos](../reviews.md#what-you-get)**: un límite mensual de uso del modelo, con los tokens y un coste estimado de cada ejecución. Al alcanzar el límite, el trabajo automático espera al mes siguiente.
- **[Schedules](../repositories.md)**: todas las tareas en segundo plano en un solo lugar, desde el análisis de avisos hasta el dreaming nocturno, con cron, zonas horarias e historial de ejecuciones.
- **[Explicación visual](../reviews.md#what-you-get)**: grafos del antes y el después de lo que cambia una pull request, un diagrama de secuencia del flujo modificado y un visor de diffs con los hallazgos en línea.
- **[Revisiones incrementales](../learning.md#your-decisions)**: un nuevo push revisa solo lo que ha cambiado, un rebase reutiliza la revisión anterior y los veredictos se conservan.
- **[Chat con un repositorio](../repositories.md)**: pregunta dónde se gestiona algo y obtén enlaces a las líneas que ha leído prism. En el Map, describe cómo se conectan los servicios y prism propone los enlaces.
- **[Usa tus propias directrices](../learning.md)**: importa reglas de revisión desde un archivo markdown. Cada revisión ya lee los archivos `CLAUDE.md`, `AGENTS.md` y `REVIEW.md` que estén en el repositorio.
- **[Correcciones a petición](../reviews.md#ask-prism-on-github)**: con `@prismreview-app please fix this` obtienes el cambio como sugerencia. Con Claude Code, un administrador puede permitir que prism lo suba a la rama de la PR.
- **[Inicio de sesión del equipo](../setup.md#team-sign-in-and-shared-tokens-admins)**: inicio de sesión con Google, roles de administrador y miembro, secretos cifrados con AES-256-GCM y un registro de auditoría de quién cambió qué.
- **[Un revisor aislado](../reviews.md#why-its-trustworthy)**: herramientas de solo lectura en un worktree por revisión, sin shell, sin red y sin tokens de GitHub.
- **[`prism eval`](../reviews.md#measuring-changes-prism-eval)**: reproduce revisiones guardadas sin conexión para medir el efecto de un cambio antes de publicarlo.

---

## Modelos compatibles

prism es la infraestructura; el modelo es un ajuste más. El verificador puede ejecutarse con un modelo distinto, para obtener una segunda opinión de otra familia de modelos.

<p>
  <a href="https://docs.claude.com/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.ai&sz=64" alt="Logotipo de Claude Code" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://docs.anthropic.com"><kbd><img src="https://www.google.com/s2/favicons?domain=anthropic.com&sz=64" alt="Logotipo de Anthropic" width="16" valign="middle" /> API de Anthropic</kbd></a> &nbsp;
  <a href="https://platform.openai.com/docs"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&sz=64" alt="Logotipo de OpenAI" width="16" valign="middle" /> OpenAI</kbd></a> &nbsp;
  <a href="https://ollama.com"><kbd><img src="https://www.google.com/s2/favicons?domain=ollama.com&sz=64" alt="Logotipo de Ollama" width="16" valign="middle" /> Ollama</kbd></a> &nbsp;
  <a href="https://docs.litellm.ai"><kbd><img src="https://www.google.com/s2/favicons?domain=litellm.ai&sz=64" alt="Logotipo de LiteLLM" width="16" valign="middle" /> LiteLLM</kbd></a> &nbsp;
  <kbd>+ cualquier endpoint compatible con OpenAI</kbd>
</p>

Compatible con OpenAI significa Azure OpenAI, OpenRouter, vLLM, LM Studio y similares; LiteLLM añade Gemini, Bedrock, Vertex, Mistral, Groq, DeepSeek y muchos más. Consulta [models.md](../models.md).

---

## Instalación

Necesitas `git`, una base de datos Postgres (versión 13 o posterior) y un proveedor de modelos. prism crea su propia GitHub App durante la configuración.

### macOS y Linux

Descarga el archivo para tu máquina desde la **[última versión](https://github.com/Sumit189/prism/releases/latest)**:

| Máquina | Archivo |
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

O compílalo con Go: `go build -o prism .`

### Docker

`docker-compose.yml` ejecuta prism y su Postgres juntos:

```sh
git clone https://github.com/Sumit189/prism && cd prism
cp .env.example .env          # set POSTGRES_PASSWORD; optionally your model's key
docker compose up -d --build
docker compose logs prism     # the sign-in link: http://127.0.0.1:4517/?t=...
```

### Primera ejecución

prism muestra un enlace de inicio de sesión (`http://127.0.0.1:4517/?t=…`) y lo abre. El asistente inicial te pide la base de datos (si no pasaste `-db`) y tu correo del trabajo, que será el del primer administrador. Después te guía por quién puede iniciar sesión, el modelo (con una comprobación en vivo), la GitHub App de prism (créala en GitHub con dos clics e instálala en los repositorios que elijas) y los repositorios que se van a revisar. Puedes cambiar cualquier paso más adelante en Settings.

La guía completa, con flags, variables de entorno, la clave secreta, el inicio de sesión con Google y los webhooks, está en **[docs/setup.md](../setup.md)**. Si quieres que un agente de programación con IA haga la configuración por ti, consulta [deploy/local.md](../../deploy/local.md) o, para un servidor de equipo en Ubuntu, [deploy/production.md](../../deploy/production.md).

---

## Precios y licencia

prism se puede usar gratis en producción para:

- particulares, y equipos en los que como máximo **5 personas** hayan creado pull requests en repositorios privados revisados por prism en cualquier periodo de 30 días (los bots no cuentan);
- la revisión de **repositorios públicos**;
- **organizaciones sin ánimo de lucro**, y escuelas y universidades para docencia o investigación.

**Los equipos y empresas** que superen esos límites necesitan una licencia comercial: [contáctanos](https://prismreview.dev/contact). Reciben un paquete compilado para ellos, sin el pie "Reviewed by prism", sin el recordatorio de uso gratuito y sin las estadísticas anónimas.

No hay claves de licencia, y la versión gratuita incluye todas las funciones. Envía **estadísticas anónimas** una vez al día (un ID de instalación aleatorio, la versión, el sistema operativo y rangos de autores de PR activos y de repositorios privados; nada de código, nombres ni repositorios), siempre activas en la versión pública: [qué se envía](../license.md#privacy-anonymous-stats) · [privacidad](https://prismreview.dev/legal/privacy#anonymous-stats).

---

## Comunidad y soporte

- **Errores y peticiones de funciones:** [GitHub Issues](https://github.com/Sumit189/prism/issues).
- **Preguntas e ideas:** [GitHub Discussions](https://github.com/Sumit189/prism/discussions).
- **Seguridad:** informa de las vulnerabilidades de forma privada, como se describe en [SECURITY.md](../../SECURITY.md).
- **Licencia comercial y ayuda con la instalación:** [prismreview.dev/contact](https://prismreview.dev/contact).
- **Sitio web:** [prismreview.dev](https://prismreview.dev).
- **Muestra tu apoyo:** dale una [estrella](https://github.com/Sumit189/prism) a este repositorio para seguir el proyecto.

---

## Desarrollo

¿Quieres contribuir o ejecutarlo desde el código fuente? Consulta [CONTRIBUTING.md](../../CONTRIBUTING.md): cómo compilar y ejecutar las pruebas, y el Contributor License Agreement que acepta cada pull request. La [guía para desarrolladores](../guide.md) explica cómo está organizado el código y qué recorrido sigue una revisión; la API HTTP está documentada en [docs/api.md](../api.md), y el proceso de publicación de versiones, en [docs/releasing.md](../releasing.md).

```sh
go build -o prism .    # one binary; the UI and prompts are embedded
scripts/test.sh        # every test, against a throwaway Postgres in Docker
```

<a href="https://github.com/Sumit189/prism/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=Sumit189/prism&max=500&columns=30" alt="Colaboradores de prism" />
</a>

## Licencia

El código fuente de prism está disponible bajo la [Business Source License 1.1](../../LICENSE). Cada versión pasa a Apache 2.0 cuatro años después de su publicación. No puedes ofrecer prism a terceros como servicio alojado de revisión de código. Encontrarás un resumen en lenguaje sencillo en [docs/license.md](../license.md).
