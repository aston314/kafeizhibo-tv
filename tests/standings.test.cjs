const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { test } = require('node:test');

// Execute the real page code without starting its load event or a browser.
function harness() {
  const listeners = {}, requests = [], focused = [];
  const retry = { addEventListener(type, handler) { this[type] = handler; } };
  const firstStandingRow = { focused: false, parentElement: null, focus() { this.focused = true; } };
  const content = { innerHTML: '', querySelectorAll() { return []; }, querySelector(selector) { return selector === '.standing-row' ? firstStandingRow : retry; } };
  const element = { addEventListener() {}, querySelectorAll() { return []; } };
  const document = {
    documentElement: { classList: { add() {} } },
    getElementById(id) { return id === 'page-content' ? content : element; },
    querySelector() { return element; }, querySelectorAll() { return []; },
    addEventListener(type, handler) { listeners[type] = handler; }
  };
  const window = { addEventListener() {} };
  const source = fs.readFileSync(path.join(__dirname, '../ui/app.js'), 'utf8').replace(/\}\(\)\);\s*$/, `
    state.page = 'standings';
    get = function (url, params, callback) {
      var request = { url: url, params: params, callback: callback, aborted: false };
      requests.push(request);
      return { abort: function () { request.aborted = true; callback(new Error('aborted')); } };
    };
    focusById = function (id) { if (!id) return false; focused.push(id); return true; };
    window.testPage = { markup: standingsMarkup, load: loadStandings, render: renderStandingsPage, state: state };
  }());`);
  vm.runInNewContext(source, { document, window, NodeList: function () {}, requests, focused });
  return { ...window.testPage, requests, focused, content, retry, firstStandingRow, window, focus(id) {
    listeners.focusin({ target: { getAttribute() { return id; } } });
  } };
}

function nba() {
  return { tabs: [{ leagueSlug: 'nba', league: 'NBA' }], standing: {
    leagueSlug: 'nba', league: 'NBA', sport: '篮球', season: '2026-2027',
    rows: ['东部', '西部'].flatMap((group, conference) => Array.from({ length: 15 }, (_, i) => ({
      group, rank: i + 1, team: `${group}球队${i + 1}`, wins: 16 - i, losses: 5 + i,
      winPercent: i === 0 ? (conference ? 0.8 : 0.762) : 0,
      gamesBehind: i === 0 ? null : i === 1 ? 0 : 0.5, streak: '1连负'
    })))
  } };
}

test('NBA keeps East/West rankings separate and formats fractional percentages and missing games behind', () => {
  const html = harness().markup(nba());
  assert.equal((html.match(/class="standing-group-row"/g) || []).length, 2);
  assert.match(html, /colspan="7">东部/); assert.match(html, /colspan="7">西部/);
  assert.ok(html.indexOf('东部球队15') < html.indexOf('>西部</th>'));
  assert.ok(html.indexOf('>西部</th>') < html.indexOf('西部球队1'));
  assert.equal((html.match(/class="standing-rank">1<\/td>/g) || []).length, 2);
  const ids = [...html.matchAll(/data-focus="(standing-row-\d+)"/g)].map(m => m[1]);
  assert.equal(ids.length, 30); assert.equal(new Set(ids).size, 30);
  assert.match(html, /76\.2%<\/td><td>-<\/td>/);
  assert.match(html, /80\.0%<\/td><td>-<\/td>/);
  assert.match(html, /0\.0%<\/td><td>0<\/td>/);
  assert.match(html, /<th scope="col">近况<\/th>/);
  assert.match(html, /class="standings-table is-basketball"/);
  assert.equal((html.match(/<col style="width:\d+%">/g) || []).length, 7);
  assert.equal([...html.matchAll(/<col style="width:(\d+)%">/g)].reduce((sum, col) => sum + Number(col[1]), 0), 100);
});

test('football keeps nine columns and zero scores, with upstream strings escaped', () => {
  const html = harness().markup({ standing: { sport: '足球', league: '<script>', rows: [
    { rank: 1, team: '<img onerror="bad">', wins: 0, goalsFor: 0, goalsAgainst: 1, points: 0 }
  ] } });
  assert.equal((html.match(/<thead>.*?<\/thead>/)[0].match(/<th[ >]/g) || []).length, 9);
  assert.match(html, /class="standing-goals">0\/1<\/td><td>-1<\/td>/);
  assert.match(html, /standing-points">0<\/td>/);
  assert.match(html, /&lt;img onerror=&quot;bad&quot;&gt;/);
  assert.ok(!html.includes('<script>'));
  assert.ok(!html.includes('standing-group-row'));
  assert.match(html, /class="standing-goals">0\/1<\/td>/);
  assert.match(html, /role="region" aria-label="&lt;script&gt;球队列表"/);
  assert.match(html, /<p>足球<\/p>/);
});

test('football preserves comparison groups, repeated teams, and missing statistics', () => {
  const html = harness().markup({ tabs: Array.from({ length: 25 }, (_, i) => ({ leagueSlug: `league-${i}`, league: `联赛${i}` })),
    standing: { league: '世界杯', sport: '足球', rows: [
      { group: 'A组', rank: 3, team: '同一球队', played: 3, points: 0 },
      { group: '最佳第三名比较', rank: 1, team: '同一球队', played: 3 }
    ] } });
  assert.equal((html.match(/role="tab"/g) || []).length, 25);
  assert.equal((html.match(/class="standing-group-row"/g) || []).length, 2);
  assert.equal((html.match(/同一球队/g) || []).length, 2);
  assert.match(html, /standing-points">0<\/td>/);
  assert.match(html, /standing-points"><\/td>/);
});

test('fresh standings entry focuses the first team row after loading', () => {
  const h = harness();
  h.load('nba');
  h.requests[0].callback(null, { data: nba() });
  assert.equal(h.firstStandingRow.focused, true);
});

test('selected NBA league and return target survive reopening the page', () => {
  const h = harness();
  h.load('nba', 'standing-nba'); h.requests[0].callback(null, { data: nba() });
  h.focus('standing-row-18');
  h.render('nav-standings');
  assert.equal(h.requests[1].params.leagueSlug, 'nba');
  h.requests[1].callback(null, { data: nba() });
  assert.equal(h.focused.at(-1), 'standing-row-18');
  assert.equal(h.window.KafeiTVSaveState().standingsLeague, 'nba');
});

test('switching leagues cancels and ignores old responses; late data does not steal sidebar focus', () => {
  const h = harness();
  h.load('premier-league'); h.load('nba');
  assert.equal(h.requests[0].aborted, true);
  h.requests[0].callback(null, { data: { standing: { league: 'stale' } } });
  assert.ok(!h.content.innerHTML.includes('stale'));
  h.focus('nav-standings');
  h.requests[1].callback(null, { data: nba() });
  assert.equal(h.focused.length, 0);
  assert.ok(h.content.innerHTML.includes('76.2%'));
  h.state.page = 'live'; const before = h.content.innerHTML;
  h.requests[1].callback(null, { data: { standing: { league: 'late' } } });
  assert.equal(h.content.innerHTML, before);
});

test('failed NBA request retries NBA and an error cannot steal focus from the sidebar', () => {
  const h = harness();
  h.load('nba'); h.focus('nav-standings');
  h.requests[0].callback(new Error('HTTP 502'));
  assert.ok(h.content.innerHTML.includes('HTTP 502'));
  assert.equal(h.focused.length, 0);
  h.retry.click();
  assert.equal(h.requests[1].params.leagueSlug, 'nba');
  h.requests[1].callback(null, { data: nba() });
  assert.equal(h.firstStandingRow.focused, true);
});

test('failed football keeps league choices, escapes error text, and permits retry', () => {
  const h = harness();
  h.load('premier-league');
  const error = new Error('<unavailable>');
  error.data = { tabs: [{ leagueSlug: 'premier-league', league: '英超' }, { leagueSlug: 'nba', league: 'NBA' }] };
  h.requests[0].callback(error);
  assert.equal((h.content.innerHTML.match(/role="tab"/g) || []).length, 2);
  assert.match(h.content.innerHTML, /data-focus="standing-nba"/);
  assert.match(h.content.innerHTML, /&lt;unavailable&gt;/);
  assert.equal(h.focused.at(-1), 'retry');
  h.retry.click();
  assert.equal(h.requests[1].params.leagueSlug, 'premier-league');
  h.requests[1].callback(new Error('网络连接失败'));
  assert.equal((h.content.innerHTML.match(/role="tab"/g) || []).length, 2);
});

test('standings uses a dedicated full-area loading panel and readable loading message', () => {
  const h = harness();
  h.load('premier-league');
  assert.match(h.content.innerHTML, /class="state-panel standings-loading"/);
  assert.match(h.content.innerHTML, /role="progressbar"/);
  assert.match(h.content.innerHTML, /正在加载积分榜/);
  const css = fs.readFileSync(path.join(__dirname, '../ui/app.css'), 'utf8');
  assert.match(css, /\.is-standings-page \.standings-loading\s*\{[^}]*flex:1 1 auto;[^}]*width:100%;[^}]*min-height:0;/);
});
