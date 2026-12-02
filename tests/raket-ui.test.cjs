const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { test } = require('node:test');

function harness() {
  const requests = [], resolved = [], loaded = [];
  const row = { innerHTML: 'old', contains() { return false; }, querySelectorAll() { return []; } };
  const element = { addEventListener() {}, querySelectorAll() { return []; }, querySelector() { return row; } };
  const document = { documentElement: { classList: { add() {} } }, getElementById() { return element; },
    querySelector() { return element; }, querySelectorAll() { return []; }, addEventListener() {} };
  const window = { addEventListener() {} };
  const source = fs.readFileSync(path.join(__dirname, '../ui/app.js'), 'utf8').replace(/\}\(\)\);\s*$/, `
    get = function (path, params, done) { requests.push({path:path,params:params,done:done}); return {abort:function(){}}; };
    api = function (path, done) { requests.push({path:path,done:done}); };
    loadPage = function (focus) { loaded.push({source:state.source,category:state.category,focus:focus}); };
    showSignalPanel = function () {}; setVideoPlaceholder = function () {};
    selectResolvedSignal = function (index, signals, url) { resolved.push({index:index,url:url}); };
    window.testPage = { state:state, categories:currentCategories, markup:renderCategories,
      discover:loadRaketCategories, bind:bindFilterButtons, select:selectSignal, card:matchCard };
  }());`);
  vm.runInNewContext(source, { window, document, requests, resolved, loaded, NodeList: function () {} });
  return { ...window.testPage, row, requests, resolved, loaded };
}

test('Raket gets dynamic Chinese sports categories without replacing other sources or late page content', () => {
  const h = harness(); h.state.source = 'raket'; h.discover(); h.discover();
  assert.equal(h.requests.length, 1);
  h.state.source = 'doubao';
  h.requests[0].done(null, { data: { categories: [{ id: 'all', label: '全部' }, { id: 'so-volleyball', label: '排球' }, { id: 'tv', label: '<电视>' }] } });
  assert.equal(h.row.innerHTML, 'old'); assert.ok(h.categories().some(c => c.id === 'hot'));
  h.state.source = 'raket'; assert.ok(h.categories().some(c => c.label === '排球'));
  assert.ok(!h.markup().includes('<电视>')); assert.ok(h.markup().includes('sports-category-row is-scrollable'));
});

test('switching back from a Raket-only filter resets it, but common basketball selection survives', () => {
  const h = harness(); let click;
  const chip = { getAttribute(name) { return name === 'data-filter' ? 'source' : name === 'data-source' ? 'doubao' : 'source-doubao'; }, addEventListener(type, handler) { click = handler; } };
  h.bind({ querySelectorAll() { return [chip]; } });
  h.state.source = 'raket'; h.state.category = '6'; click();
  assert.equal(h.loaded[0].category, 'all'); assert.equal(h.loaded[0].source, 'doubao');
  h.state.source = 'raket'; h.state.category = '2'; click(); assert.equal(h.loaded[1].category, '2');
});

test('rapidly switching commentary ignores the older resolved URL and a closed player', () => {
  const h = harness(), signals = [{ resolve: '/first' }, { resolve: '/second' }];
  h.state.room = { signals };
  h.select(0, signals); h.select(1, signals);
  h.requests[1].done(null, { data: { url: 'https://example/second.m3u8' } });
  h.requests[0].done(null, { data: { url: 'https://example/first.m3u8' } });
  assert.equal(h.resolved.length, 1); assert.equal(h.resolved[0].index, 1);
  h.select(0, signals); h.state.room = null;
  h.requests[2].done(null, { data: { url: 'https://example/old-room.m3u8' } });
  assert.equal(h.resolved.length, 1);
});

test('single event cards show their title without a fabricated opponent and preserve sport/date', () => {
  const html = harness().card({ id: 'event-1', source: 'raket', title: 'Day 4 <Final>', event: true,
    sport_type: 'so-other', match_date: 1796202000000, status: 'live' }, 'live');
  assert.ok(html.includes('event-title">Day 4 &lt;Final&gt;'));
  assert.ok(!html.includes('客队'));
  assert.ok(html.includes('data-api-sport="so-other"')); assert.ok(html.includes('data-api-date="1796202000000"'));
});
