'use strict';
// Guided connections in Settings: the Slack app (Integrations → Slack). app.js hands its helpers over as
// window.prismUI and calls these from its admin sections. Every step shows what prism checked live, and the exact fix.
// Tokens and secrets are only ever typed in: the API never returns them.
window.prismConnect = (() => {
  const U = () => window.prismUI;
  const step = (n, ok, title, body, o = {}) => `<li class="cx-step${ok === true ? ' ok' : ok === false ? ' bad' : ''}${o.off ? ' off' : ''}"${o.id ? ` id="${o.id}"` : ''}>
    <span class="cx-n" aria-hidden="true">${ok === true ? '✓' : ok === false ? '!' : n}</span>
    <div class="cx-b"><h4>${title}${ok === true ? ' <span class="sr">done</span>' : ''}</h4>${body}</div></li>`;
  const note = (kind, html) => `<p class="cx-note ${kind}"><span class="dot ${kind === 'ok' ? 'green' : kind === 'bad' ? 'red' : kind === 'wait' ? 'amber' : ''}"></span><span>${html}</span></p>`;
  const copyRow = (label, value, id) => { const { esc, ICON } = U(); return `<div class="cx-copy"><span class="cx-k">${label}</span><code class="adm-code"${id ? ` id="${id}"` : ''}>${esc(value)}</code><button class="btn quiet sm" type="button" data-cx-copy="${esc(value)}" aria-label="Copy ${esc(label)}">${ICON.copy}Copy</button></div>`; };
  const wireCopy = (box) => { const { $$, copyText } = U(); $$('[data-cx-copy]', box).forEach((b) => (b.onclick = () => copyText(b.dataset.cxCopy, 'Copied'))); };
  const secretField = (id, label, set, ph) => `<label class="fl" for="${id}">${label}</label><div class="adm-row"><input id="${id}" type="password" autocomplete="new-password" spellcheck="false" placeholder="${set ? 'Saved. Paste a new one to replace it' : ph}"><button class="btn" type="submit">${set ? 'Replace and check' : 'Save and check'}</button></div>`;

  // ---------- Slack ----------
  const SOCKET_ST = { connected: ['ok', 'Connected to Slack'], connecting: ['wait', 'Connecting to Slack…'], reconnecting: ['wait', 'Reconnecting to Slack…'], error: ['bad', 'Not connected'], off: ['', 'Not connected yet'] };
  let slackPoll = 0;
  // prism's app icon (ui/app-icon.png, 1024 px): Slack and GitHub manifests can't carry an icon, so it is uploaded by hand.
  function iconRow(how) {
    const { esc } = U();
    return `<div class="cx-icon"><img src="app-icon.png" width="48" height="48" alt="prism’s app icon"><div><p class="hint">${how}</p>
      <a class="btn quiet sm" href="app-icon.png" download="prism-icon.png">Download the icon</a></div></div>`;
  }
  function slack(box, v, reload) {
    const { $, $$, esc, api, toast, busy, confirmDlg, ICON, ago } = U();
    clearTimeout(slackPoll);
    const mode = v.mode, sock = v.socket || { state: 'off' }, socket = mode === 'socket';
    const botOK = v.bot_token_set && !!v.team;
    const [sk, sw] = SOCKET_ST[sock.state] || SOCKET_ST.off;
    const head = v.set ? `Connected to <b>${esc(v.team || 'your workspace')}</b> · ${socket ? 'Socket Mode' : 'HTTP'}${socket ? ` · ${{ connected: 'connected', connecting: 'connecting…', reconnecting: 'reconnecting…', error: 'not connected' }[sock.state] || 'not connected yet'}` : ''}` : v.bot_token_set ? 'Almost there: finish the steps below' : 'Not connected';
    const other = socket ? 'http' : 'socket';
    box.innerHTML = `<h3>Slack</h3>
      <p class="cx-state"><span class="dot ${v.set && (!socket || sock.state === 'connected') ? 'green' : v.set ? 'amber' : ''}"></span><span>${head}. People mention <b>@prism review &lt;PR link&gt;</b> or type <b>/prism review &lt;PR link&gt;</b>.</span></p>
      <p class="hint">Your team’s own Slack app: messages go between your Slack workspace and this prism only. Only repositories with on-demand reviews on can be reviewed from Slack.</p>
      <div class="fl" id="cx-sl-ml">How Slack reaches prism</div>
      <div class="cx-modes" role="radiogroup" aria-labelledby="cx-sl-ml">
        ${[['socket', 'Socket Mode', 'prism connects out to Slack. Works on a laptop, behind a firewall, with no public URL.'], ['http', 'HTTP', `Slack calls <code>${esc(v.request_url)}</code>. Needs a public https URL.`]].map(([k, l, d]) => `<label class="cx-mode"><input type="radio" name="cx-sl-mode" value="${k}"${k === mode ? ' checked' : ''}><span><span class="cx-mt"><b>${l}</b>${k === v.default_mode ? '<span class="pill">recommended here</span>' : ''}</span><span class="hint">${d}</span></span></label>`).join('')}
      </div>
      ${mode === 'http' && !v.public_https ? note('bad', `Slack can’t reach <code>${esc(v.request_url)}</code>: set a public <b>https</b> URL above, or use Socket Mode.`) : ''}
      <ol class="cx-steps">
        ${step(1, botOK ? true : null, 'Create the Slack app', `<p class="hint">Opens Slack with prism’s app filled in (name, bot user, the <code>/prism</code> command, the scopes it needs${socket ? ', Socket Mode on' : ', the request URL'}). Pick your workspace, then <b>Next → Create</b>.</p>
          <div class="adm-f"><a class="btn primary" href="${esc(v.create_urls[mode])}" target="_blank" rel="noopener">Create Slack app ${ICON.external}</a><button class="btn quiet" type="button" data-sl-copyman>${ICON.copy}Copy manifest</button></div>
          ${iconRow('Slack can’t take an icon from the manifest. After creating the app, open <b>Basic Information → Display Information → App icon</b> and upload this one (Slack wants a square of 512 to 2000 pixels; it is 1024).')}
          <details class="howto"><summary>Slack didn’t open the form? Create it from the manifest by hand</summary><ol><li>Open <a href="https://api.slack.com/apps?new_app=1" target="_blank" rel="noopener">api.slack.com/apps</a> → <b>Create New App → From a manifest</b>, and pick your workspace.</li><li>Choose <b>JSON</b>, paste the manifest below, then <b>Next → Create</b>.</li></ol><pre class="adm-pre">${esc(v.manifest)}</pre></details>
          <p class="hint">Changing the mode later? In the app, switch <b>Settings → Socket Mode</b> ${socket ? 'on' : 'off'} and ${socket ? 'clear' : 'set'} the request URLs, or create a new app from the ${socket ? 'Socket Mode' : 'HTTP'} manifest.</p>`)}
        ${step(2, botOK ? true : v.bot_token_set ? false : null, 'Install it to your workspace and paste the bot token', `<p class="hint">In the app: <b>Install App → Install to Workspace → Allow</b>. Then copy <b>OAuth &amp; Permissions → Bot User OAuth Token</b> (starts with <code>xoxb-</code>). prism checks it with Slack.</p>
          <form class="adm" data-sl="bot_token" novalidate>${secretField('cx-sl-bot', 'Bot User OAuth Token', v.bot_token_set, 'xoxb-…')}<p class="err" role="alert" hidden></p></form>
          ${botOK ? note('ok', `Workspace <b>${esc(v.team)}</b> · bot <b>@${esc(v.bot_name || 'prism')}</b>`) : ''}`)}
        ${socket ? step(3, sock.state === 'connected' ? true : sock.state === 'error' ? false : null, 'Turn on Socket Mode: paste an app-level token', `<p class="hint">In the app: <b>Basic Information → App-Level Tokens → Generate Token and Scopes</b>, add the scope <code>connections:write</code>, then <b>Generate</b>. Paste the token (starts with <code>xapp-</code>): prism opens its connection to Slack with it.</p>
          <form class="adm" data-sl="app_token" novalidate>${secretField('cx-sl-app', 'App-level token', v.app_token_set, 'xapp-…')}<p class="err" role="alert" hidden></p></form>
          ${v.app_token_set ? note(sk, `${esc(sw)}${sock.since ? ` · since ${esc(ago(sock.since))}` : ''}${sock.error ? `: ${esc(sock.error)}` : ''}${sock.last_event_at ? ` · last event ${esc(ago(sock.last_event_at))}` : ''}${sock.reconnects ? ` · ${sock.reconnects} reconnect${sock.reconnects === 1 ? '' : 's'}` : ''}`) : ''}`, { id: 'cx-sl-s3' })
        : step(3, v.signing_secret_set && v.last_request_at ? true : null, 'Paste the signing secret, and let Slack check the request URL', `<p class="hint">Copy <b>Basic Information → App Credentials → Signing Secret</b>. prism signs a test request with it and runs it through its own check before saving.</p>
          <form class="adm" data-sl="signing_secret" novalidate>${secretField('cx-sl-sec', 'Signing Secret', v.signing_secret_set, '')}<p class="err" role="alert" hidden></p></form>
          ${copyRow('Request URL', v.request_url)}
          <p class="hint">The manifest already set it for events and <code>/prism</code>. If <b>Event Subscriptions</b> says the URL isn’t verified, click <b>Retry</b> there once the secret is saved.</p>
          ${v.signing_secret_set ? note(v.last_request_at ? 'ok' : 'wait', v.last_request_at ? `Slack reached prism · last request ${esc(ago(v.last_request_at))}` : 'Saved. Waiting for Slack’s first request (mention @prism, or click Retry in Event Subscriptions)') : ''}`)}
        ${step(4, v.channel ? true : null, 'Invite @prism to a channel, and pick where notifications go', `<p class="hint">In Slack, in the channel: ${copyRow('Command', '/invite @prism')}Then load the channels prism is in and pick one for notifications (new high or critical security advisories on a main branch).</p>
          <div class="adm-row"><select class="sel" id="cx-sl-ch" aria-label="Notification channel"${botOK ? '' : ' disabled'}>${v.channel ? `<option value="${esc(v.channel)}">${esc(v.channel)}</option>` : '<option value="">Load the channels first</option>'}</select><button class="btn quiet" type="button" id="cx-sl-load"${botOK ? '' : ' disabled'}>${ICON.refresh}Load channels</button><button class="btn" type="button" id="cx-sl-pick"${botOK ? '' : ' disabled'}>Save</button></div>
          <p class="err" id="cx-sl-cherr" role="alert" hidden></p>`, { off: !botOK })}
        ${step(5, null, 'Send a test message', `<p class="hint">prism posts a hello in the notification channel, so you see it arrive.</p><div class="adm-f"><button class="btn" type="button" id="cx-sl-test"${botOK && v.channel ? '' : ' disabled'}>${ICON.send}Send a test message</button></div><p class="err" id="cx-sl-terr" role="alert" hidden></p>`, { off: !(botOK && v.channel), id: 'cx-sl-s5' })}
      </ol>
      ${v.bot_token_set || v.app_token_set || v.signing_secret_set ? '<div class="adm-f"><button class="btn quiet" type="button" data-sl-off>Disconnect Slack</button></div>' : ''}`;
    wireCopy(box);
    $('[data-sl-copyman]', box).onclick = () => U().copyText(v.manifest, 'Manifest copied');
    $$('input[name="cx-sl-mode"]', box).forEach((r) => (r.onchange = async () => {
      try { await api('/api/integrations/slack', { method: 'PUT', body: { mode: r.value } }); reload(); } catch (x) { toast(x.message, true); reload(); }
    }));
    $$('form[data-sl]', box).forEach((f) => (f.onsubmit = async (e) => {
      e.preventDefault();
      const err = $('.err', f), inp = $('input', f), val = inp.value.trim();
      if (!val) { err.textContent = 'Paste it first.'; err.hidden = false; return; }
      err.hidden = true;
      try {
        await busy($('[type="submit"]', f), f.dataset.sl === 'app_token' ? 'Connecting…' : 'Checking…', api('/api/integrations/slack', { method: 'PUT', body: { mode, [f.dataset.sl]: val } }));
        toast('Saved'); reload();
      } catch (x) { err.textContent = x.message; err.hidden = false; }
    }));
    const sel = $('#cx-sl-ch', box), cherr = $('#cx-sl-cherr', box);
    $('#cx-sl-load', box).onclick = async (e) => {
      cherr.hidden = true;
      try {
        const r = await busy(e.currentTarget, 'Loading…', api('/api/integrations/slack/channels'));
        sel.innerHTML = r.channels.length ? r.channels.map((c) => `<option value="${esc(c.id)}"${c.id === v.channel ? ' selected' : ''}>${c.private ? '🔒 ' : '#'}${esc(c.name)}</option>`).join('') : '<option value="">prism isn’t in any channel yet: /invite @prism</option>';
      } catch (x) { cherr.textContent = x.message; cherr.hidden = false; }
    };
    $('#cx-sl-pick', box).onclick = async (e) => {
      cherr.hidden = true;
      if (!sel.value) { cherr.textContent = 'Load the channels and pick one.'; cherr.hidden = false; return; }
      try { await busy(e.currentTarget, 'Saving…', api('/api/integrations/slack/channel', { method: 'PUT', body: { channel: sel.value } })); toast('Notification channel saved'); reload(); } catch (x) { cherr.textContent = x.message; cherr.hidden = false; }
    };
    $('#cx-sl-test', box).onclick = async (e) => {
      const terr = $('#cx-sl-terr', box);
      terr.hidden = true;
      try { await busy(e.currentTarget, 'Sending…', api('/api/integrations/slack/test', { method: 'POST', body: {} }), { done: 'Sent' }); $('#cx-sl-s5', box)?.classList.add('ok'); toast('Test message sent: check the channel'); } catch (x) { terr.textContent = x.message; terr.hidden = false; }
    };
    const off = $('[data-sl-off]', box);
    if (off) off.onclick = async () => { if (await confirmDlg({ title: 'Disconnect Slack?', text: 'Mentions and /prism stop working until you connect it again. prism forgets the tokens and the secret.', action: 'Disconnect', danger: true })) { await busy(off, 'Disconnecting…', api('/api/integrations/slack', { method: 'DELETE' })).catch((x) => toast(x.message, true)); reload(); } };
    // the connection's state live, while it is getting there ('error': Slack refused it, the admin has to act)
    if (socket && v.app_token_set && sock.state !== 'connected' && sock.state !== 'off' && sock.state !== 'error') {
      slackPoll = setTimeout(async () => {
        if (!box.isConnected) return;
        try { const nv = await api('/api/integrations/slack', { quiet: true }); if (box.isConnected && !box.contains(document.activeElement)) slack(box, nv, reload); else if (box.isConnected) slackPoll = setTimeout(() => slack(box, nv, reload), 3000); } catch {}
      }, 2500);
    }
  }

  // ---------- GitHub: prism's own GitHub App, the only way prism reaches GitHub ----------
  const PERM_NAME = { metadata: 'Metadata', contents: 'Contents', pull_requests: 'Pull requests', issues: 'Issues', statuses: 'Commit statuses' };
  const PERM_WHY = { metadata: 'repositories, branch rules, who may ask prism', contents: 'clone and fetch the code under review', pull_requests: 'read pull requests, post reviews and replies, resolve threads', issues: 'the summary comment and answers on the conversation, reactions, linked issues', statuses: 'the “prism” status on reviewed commits (the merge gate; optional)' };
  const access = (v) => (v === 'write' ? 'Read and write' : v === 'read' ? 'Read' : v || '—');
  // the browser came back from GitHub: finish creating the app (code and state) or note the installation
  let ghReturnDone = false;
  async function ghReturn(reload) {
    if (ghReturnDone) return;
    const h = location.hash, i = h.indexOf('?');
    if (i < 0) return;
    const q = new URLSearchParams(h.slice(i + 1));
    const code = q.get('ghapp_code'), state = q.get('ghapp_state'), installed = q.get('ghapp_installed'), failed = q.get('ghapp_error');
    if (!code && installed == null && !failed) return;
    ghReturnDone = true;
    history.replaceState(null, '', `${location.pathname}${location.search}#/settings?sec=github`); // the code works once: never leave it in the address
    const { api, toast } = U();
    if (failed) { toast('GitHub didn’t send the app back: start again', true); return; }
    try {
      if (code) { const nv = await api('/api/github-app/convert', { method: 'POST', body: { code, state } }); toast(`GitHub App ${nv.github.app.name || nv.github.app.slug} created. Now install it`); return reload(nv); }
      const nv = await api('/api/github-app/refresh', { method: 'POST' }); toast('Installation noted'); return reload(nv);
    } catch (x) { toast(x.message, true); }
  }

  function githubApp(box, v, reload) {
    if (!box) return;
    const { $, $$, esc, api, toast, busy, confirmDlg, ICON, ago } = U();
    const gh = v.github, a = gh.app || {}, created = !!a.set, insts = a.installations || [], installed = insts.some((x) => !x.suspended);
    const wanted = a.wanted || {};
    // Commit statuses are optional: listed only when the app has them (or, before it exists, when ticked)
    const permRows = (have, statuses) => Object.keys(PERM_NAME).filter((k) => k !== 'statuses' || (have ? have.statuses : statuses || wanted.statuses)).map((k) => `<li><span class="dot ${!have || have[k] === wanted[k] || (k === 'contents' && have[k] === 'write' && a.push) ? 'green' : have[k] ? 'amber' : 'red'}"></span><div><b>${PERM_NAME[k]}</b>: ${access(have ? have[k] : wanted[k] || 'write')} <span class="muted">· ${PERM_WHY[k]}</span></div></li>`).join('');
    const hook = a.hook || {};
    const hookNote = !created ? '' : hook.active ? note(a.hook.last_delivery ? (a.hook.last_status >= 200 && a.hook.last_status < 300 ? 'ok' : 'bad') : 'wait', `Webhooks: <b>on, through the app</b> for every installed repository, to <code>${esc(hook.url)}</code>${a.hook.last_delivery ? ` · last delivery ${esc(ago(a.hook.last_delivery))} (HTTP ${a.hook.last_status})` : ' · no delivery yet'}`)
      : hook.pending ? note('wait', `Webhook URL and secret are set. Last step on GitHub: open <a href="${esc(a.settings_url)}" target="_blank" rel="noopener">the app’s settings</a>, tick <b>Active</b> under Webhook and save. Then click Check again.`)
      : a.public ? note('wait', 'Webhooks: off. prism’s URL is public now: turn the app’s webhook on and GitHub tells prism about pull requests as they happen.') : note('', `Webhooks: off, because GitHub can’t reach <code>${esc(v.base_url || 'this prism')}</code>. prism polls GitHub instead (how often: <a href="#/schedules?job=watch">Schedules</a>). Set a public URL under Integrations to turn webhooks on.`);
    box.innerHTML = `<ol class="cx-steps">
      ${step(1, created ? true : null, 'Create prism’s GitHub App', created ? `${note('ok', `<b><a href="${esc(a.html_url)}" target="_blank" rel="noopener">${esc(a.name || a.slug)}</a></b> on ${a.owner_type === 'Organization' ? 'the organization' : ''} <b>${esc(a.owner)}</b> · private to it · posts as <b>@${esc(a.posts_as)}</b>`)}<p class="hint"><a href="${esc(a.settings_url)}" target="_blank" rel="noopener">The app’s settings on GitHub ${ICON.external}</a></p>`
        : `<p class="hint">GitHub opens with prism’s app filled in: check the name and click <b>Create GitHub App</b>. GitHub then sends you back here. Your account or organization owns the app; prism keeps its private key, never shown again.</p>
        <form class="adm" id="cx-gha-f" novalidate>
          <fieldset class="gh-acct"><legend class="fl">Create it on</legend>
            <label class="chk"><input type="radio" name="cx-gha-on" value="org" checked><span>An organization <span class="muted">(you need to be one of its owners, or an app manager)</span></span></label>
            <label class="chk"><input type="radio" name="cx-gha-on" value="me"><span>My personal account</span></label>
          </fieldset>
          <div id="cx-gha-org-row"><label class="fl" for="cx-gha-org">Organization</label><input id="cx-gha-org" autocomplete="off" spellcheck="false" placeholder="prism, as in github.com/prism"></div>
          <label class="fl" for="cx-gha-name">App name</label><input id="cx-gha-name" autocomplete="off" spellcheck="false" maxlength="34" placeholder="Leave empty: prism picks a free name">
          <p class="hint">App names are unique across all of GitHub. If the name is taken, GitHub says so on its page: change it there and create again.</p>
          <label class="chk"><input type="checkbox" id="cx-gha-push"><span>Let prism push changes people ask for <span class="muted">(Contents: Read and write; otherwise Read)</span></span></label>
          <label class="chk"><input type="checkbox" id="cx-gha-statuses"><span>Set a “prism” status on pull requests <span class="muted">(commit statuses: write)</span></span></label>
          <p class="hint">Only needed if branch protection should require prism’s status (the “Fail the status on high findings” switch). Off: one fewer write permission.</p>
          <details class="howto"><summary>What the app may do</summary><ul class="cx-perms" id="cx-gha-perms">${permRows(null, false)}</ul><p class="hint">Nothing else: no Administration, no Workflows, no members or organization permissions. ${a.public ? `Webhook events go to <code>${esc(v.base_url)}/hooks/github</code>.` : 'Its webhook starts off: GitHub can’t reach this prism, so prism checks GitHub every 15 minutes.'}</p></details>
          <p class="err" role="alert" hidden></p>
          <div class="adm-f"><button class="btn primary" type="submit">Create on GitHub ${ICON.external}</button></div>
          ${iconRow('GitHub can’t take a logo from the manifest either. After creating the app, open its settings: <b>General → Display information → Upload a logo</b>, and use this one.')}
        </form>`)}
      ${step(2, installed ? true : created && !installed ? null : null, 'Install it on your repositories', !created ? '<p class="hint">After the app is created.</p>' : `<p class="hint">Pick the repositories prism reviews. GitHub sends you back here. An organization owner has to approve installing it on the organization’s repositories: GitHub asks them if you aren’t one.</p>
        ${installed ? `<ul class="cx-events">${insts.map((x) => `<li><b>${esc(x.account)}</b>: ${x.suspended ? 'suspended' : `${x.selection === 'all' ? 'all repositories' : `${x.repos} ${x.repos === 1 ? 'repository' : 'repositories'}`}`}${x.pending ? ' · <span class="muted">new permissions wait for the owner’s approval</span>' : ''} · <a href="${esc(x.manage_url)}" target="_blank" rel="noopener">manage</a></li>`).join('')}</ul>` : ''}
        <div class="adm-f"><a class="btn${installed ? ' quiet' : ' primary'}" href="${esc(a.install_url)}">${installed ? 'Install on more repositories' : 'Install on GitHub'}</a><button class="btn quiet" type="button" id="cx-gha-re">${ICON.refresh}Check again</button></div>
        ${installed ? note('ok', `Done. prism reads pull requests and posts as <b>@${esc(a.posts_as)}</b>, its own bot. People call it with <b>@${esc(a.slug)}</b> in a pull request comment, like <code>@${esc(a.slug)} review</code>. Tokens last an hour and are renewed by prism.`) : ''}`, { off: !created })}
      ${step(3, created && hook.active ? (a.hook.last_delivery && a.hook.last_status >= 300 ? false : true) : null, 'Webhooks', !created ? '<p class="hint">After the app is created.</p>' : `${hookNote}${!hook.active && !hook.pending && a.public ? '<div class="adm-f"><button class="btn" type="button" id="cx-gha-hook">Turn on the app’s webhook</button></div><p class="err" role="alert" hidden></p>' : ''}`, { off: !created, id: 'cx-gha-s4' })}
      ${created ? step(4, a.missing?.length ? false : a.wider?.length || a.missing_events?.length ? null : a.permissions ? true : null, 'Permissions', `<ul class="cx-perms">${permRows(a.permissions || null)}</ul>
        ${(a.wider || []).map((w) => `<p class="gh-warn"><span class="dot amber"></span><span>Someone widened this on GitHub: ${esc(w)}. prism never needs it: narrow it on the app’s settings page.</span></p>`).join('')}
        ${(a.missing || []).map((w) => `<p class="gh-warn"><span class="dot red"></span><span>The app lacks ${esc(w)}: add it on the app’s settings page, then the owners approve it.</span></p>`).join('')}
        ${(a.missing_events || []).map((ev) => `<p class="gh-warn"><span class="dot amber"></span><span>The app doesn’t send ${esc(ev)} events. In the App’s settings, under Permissions &amp; events, tick ${esc(ev)}.</span></p>`).join('')}
        ${a.statuses ? '' : '<p class="hint">No Commit statuses: prism sets no “prism” status on pull requests. To use “Fail the status on high findings”, add “Commit statuses: read and write” in the app’s permissions on GitHub, then Check again.</p>'}
        <p class="hint">prism never needs admin rights: not on your repositories, not on your organization.${a.checked_at ? ` Checked with GitHub ${esc(ago(a.checked_at))}.` : ''}</p>`) : ''}
    </ol>
    ${created ? '<div class="adm-f"><button class="btn quiet" type="button" id="cx-gha-forget">Forget this app</button></div>' : ''}`;
    ghReturn(reload);
    const f = $('#cx-gha-f', box);
    if (f) {
      const on = () => $('input[name="cx-gha-on"]:checked', f).value;
      const orgIn = $('#cx-gha-org', f), nameIn = $('#cx-gha-name', f);
      // left empty, prism names the app itself (prism-<owner>) and picks a free name if GitHub has that one already
      const suggest = () => { nameIn.placeholder = on() === 'org' && orgIn.value.trim() ? `prism-${orgIn.value.trim().toLowerCase()}`.slice(0, 34) + ' (or a free name near it)' : 'Leave empty: prism picks a free name'; };
      orgIn.oninput = suggest;
      $$('input[name="cx-gha-on"]', f).forEach((r) => (r.onchange = () => { $('#cx-gha-org-row', f).hidden = on() !== 'org'; suggest(); }));
      suggest();
      const stBox = $('#cx-gha-statuses', f);
      stBox.onchange = () => { $('#cx-gha-perms', f).innerHTML = permRows(null, stBox.checked); };
      f.onsubmit = async (e) => {
        e.preventDefault();
        const err = $('.err', f), org = on() === 'org' ? orgIn.value.trim() : '';
        err.hidden = true;
        if (on() === 'org' && !org) { err.textContent = 'Type the organization’s GitHub name.'; err.hidden = false; orgIn.focus(); return; }
        try {
          const r = await busy($('[type="submit"]', f), 'Opening GitHub…', api('/api/github-app/manifest', { method: 'POST', body: { org, name: nameIn.value.trim(), push: $('#cx-gha-push', f).checked, statuses: stBox.checked } }));
          // GitHub takes the manifest as a form post from the browser: prism never sees the admin's GitHub session
          const form = Object.assign(document.createElement('form'), { method: 'POST', action: r.action });
          form.append(Object.assign(document.createElement('input'), { type: 'hidden', name: 'manifest', value: r.manifest }));
          document.body.append(form);
          form.submit();
        } catch (x) {
          err.textContent = x.message; err.hidden = false;
          const sug = x.status === 409 && x.data?.name_taken && x.data.suggestion;
          if (sug) {
            const b = Object.assign(document.createElement('button'), { type: 'button', className: 'btn quiet sm', textContent: `Use “${sug}”` });
            b.onclick = () => { nameIn.value = sug; err.hidden = true; nameIn.focus(); };
            err.append(' ', b);
          }
        }
      };
    }
    const re = $('#cx-gha-re', box);
    if (re) re.onclick = async () => { try { reload(await busy(re, 'Checking…', api('/api/github-app/refresh', { method: 'POST' }))); } catch (x) { toast(x.message, true); } };
    const hk = $('#cx-gha-hook', box);
    if (hk) hk.onclick = async () => {
      const err = hk.closest('.cx-b').querySelector('.err');
      try {
        const r = await busy(hk, 'Turning on…', api('/api/github-app/webhook', { method: 'POST' }));
        await reload(r.settings);
        toast('Webhook URL and secret set. Last step: tick Active on the app’s page', { action: { label: 'Open the app’s settings', href: r.settings_url } });
      } catch (x) { err.textContent = x.message; err.hidden = false; }
    };
    const fg = $('#cx-gha-forget', box);
    if (fg) fg.onclick = async () => {
      if (!(await confirmDlg({ title: 'Forget the GitHub App?', text: 'prism forgets its key and is no longer connected to GitHub, until you create a new app. The app stays on GitHub until you delete it there (the app’s settings → Advanced → Delete).', action: 'Forget', danger: true }))) return;
      try { reload(await busy(fg, 'Forgetting…', api('/api/github-app', { method: 'DELETE' }))); } catch (x) { toast(x.message, true); }
    };
  }

  // ---------- Overview: what an admin should know about the integrations ----------
  function overview(h) {
    if (!h) return '';
    const { esc, ago } = U();
    const w = h.webhooks || {}, k = w.hook, sl = h.slack || {};
    // the GitHub App's webhook: the only one, for every repository the app is installed on
    const hook = !k ? ['', 'no GitHub App yet'] : k.failing ? ['red', 'failing: a delivery’s signature didn’t match the app’s secret'] : w.app ? ['green', `on, through the GitHub App${k.last_delivery ? ` · last delivery ${ago(k.last_delivery)}` : ''}`]
      : k.pending ? ['amber', 'waiting: tick Active on the app’s page'] : !w.public ? ['', `off: GitHub can’t reach prism, so ${w.polling}`] : ['', `off: ${w.polling}`];
    const SL = { off: ['', 'not connected'], incomplete: ['amber', 'setup not finished'], connected: ['green', 'connected (Socket Mode)'], connecting: ['amber', 'connecting…'], reconnecting: ['amber', 'reconnecting…'], error: ['red', 'not connected: see Settings'], ready: ['green', 'ready (HTTP)'] };
    const [sc, st] = SL[sl.state] || SL.off;
    return `<section class="sec"><div class="sec-h"><h2>Integrations</h2><a href="#/settings?sec=integrations">Settings</a></div><ul class="setup">
      <li><span class="dot ${hook[0]}"></span><div><b><a href="#/settings?sec=github">GitHub webhook</a></b> ${esc(hook[1])}</div></li>
      <li><span class="dot ${sc}"></span><div><b><a href="#/settings?sec=integrations&card=slack">Slack</a></b> ${esc(st)}${sl.team ? ` · ${esc(sl.team)}` : ''}</div></li></ul></section>`;
  }

  return { slack, githubApp, overview, step, note, copyRow, wireCopy, secretField };
})();
