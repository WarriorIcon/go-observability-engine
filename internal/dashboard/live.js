// Refresh the server-rendered report and fetch the longer history independently.
(() => {
  const find = (selector, root = document) => root.querySelector(selector);
  const main = find('main[data-mode="live"]');
  if (!main) return;

  const project = main.dataset.project;
  const source = main.dataset.source;
  const toggle = find('#pause');
  const history = find('#history');
  const list = find('#minutes');
  const hint = find('#hint');
  let paused = false;
  let failed = false;
  let busy = false;
  let nextHistory = 0;
  let timer;

  toggle.hidden = history.hidden = false;

  function inspecting() {
    return find('details[open]') || find('#details summary:focus-visible, #reading a:focus-visible');
  }

  function status() {
    const label = find('#poll');
    label.classList.toggle('warn', failed);
    label.textContent = paused ? 'Updates paused.' :
      inspecting() ? 'Updates paused while you inspect this minute.' :
      failed ? 'Update failed. Showing the last report and retrying in 5 seconds.' :
      'Updates every 5 seconds. Open a log entry to pause.';
  }

  function request(url) {
    return fetch(url, {
      mode: 'same-origin', redirect: 'error', cache: 'no-store',
      signal: AbortSignal.timeout(4000)
    });
  }

  async function refreshReport() {
    try {
      const response = await request(location.href);
      // A 503 can still contain a valid report explaining the missing evidence.
      if (!response.ok && response.status !== 503) throw Error();
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      const report = find('main[data-mode="live"]', page);
      if (report?.dataset.project !== project || !find('#reading', report) ||
          !find('#details', report) || !find('#pin', page) || !find('#json', page)) throw Error();
      if (paused || inspecting() || document.hidden) return;
      // A switch between standalone and shared changes the history labels too.
      if (report.dataset.source !== source) {
        location.reload();
        return;
      }
      for (const id of ['#reading', '#details']) find(id).replaceWith(find(id, report));
      for (const id of ['#pin', '#json']) find(id).href = find(id, page).getAttribute('href');
      failed = false;
    } catch {
      failed = true;
    }
    status();
  }

  const date = new Intl.DateTimeFormat('en-GB', {day:'numeric', month:'short', timeZone:'UTC'});
  const clock = time => time.toISOString().slice(11, 16);

  function replayLink(minute) {
    const end = new Date(minute.end);
    const start = new Date(end.getTime() - 60000);
    const link = document.createElement('a');
    link.href = '?service=shortener&end=' + encodeURIComponent(minute.end);
    const label = document.createElement('time');
    label.dateTime = minute.end;
    label.textContent = date.format(start) + ' ' + clock(start) + '–' + clock(end);
    const count = document.createElement('b');
    count.textContent = minute.server_errors + ' 5xx';
    link.append(label, count);
    return link;
  }

  async function refreshHistory() {
    try {
      const response = await request('/v1/projects/' + project + '/error-minutes');
      if (!response.ok) throw Error();
      const data = await response.json();
      if (data.project_id !== project || data.metrics_source !== source || !Array.isArray(data.minutes)) throw Error();
      if (paused || document.hidden || list.contains(document.activeElement)) return;
      const links = data.minutes.map(replayLink);
      const through = new Date(data.through);
      find('#through').textContent = 'Last 24 hours through ' + clock(through) + ' UTC';
      list.replaceChildren(...links);
      hint.classList.remove('warn');
      hint.textContent = links.length ?
        (source === 'edge' ? 'Open a minute to compare customer responses with the requests the app handled.' :
          'Open a completed minute to investigate. A single incident can span several minutes.') :
        'No 5xx errors found in the available samples. Missing minutes can hide failures.';
      nextHistory = Date.now() + 60000;
    } catch {
      hint.classList.add('warn');
      hint.textContent = 'History unavailable.' + (list.childElementCount ? ' Showing the previous results.' : '');
      nextHistory = Date.now() + 15000;
    }
  }

  // Re-arm only after the previous reads finish. Background tabs do no polling.
  async function update(immediate = false) {
    clearTimeout(timer);
    status();
    if (paused || document.hidden || busy) return;
    if (immediate && !inspecting()) {
      busy = true;
      const reads = [refreshReport()];
      if (Date.now() >= nextHistory) reads.push(refreshHistory());
      await Promise.all(reads);
      busy = false;
    }
    if (!paused && !document.hidden) timer = setTimeout(() => update(true), 5000);
  }

  toggle.addEventListener('click', () => {
    paused = !paused;
    toggle.textContent = paused ? 'Resume updates' : 'Pause updates';
    update(!paused);
  });
  main.addEventListener('toggle', () => update(), true);
  document.addEventListener('visibilitychange', () => update(true));
  window.addEventListener('pageshow', event => { if (event.persisted) update(true); });
  status();
  refreshHistory();
  update();
})();
