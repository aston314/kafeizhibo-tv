const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { test } = require('node:test');

function harness() {
  const requests = [], restored = [];
  const content = { innerHTML: '', querySelectorAll() { return []; } };
  const element = { addEventListener() {}, querySelectorAll() { return []; } };
  const document = {
    documentElement: { classList: { add() {} } },
    getElementById(id) { return id === 'page-content' ? content : element; },
    querySelector() { return element; },
    querySelectorAll() { return []; },
    addEventListener() {}
  };
  const window = { addEventListener() {} };
  const source = fs.readFileSync(path.join(__dirname, '../ui/app.js'), 'utf8').replace(/\}\(\)\);\s*$/, `
    api = function (path, done) { requests.push({path:path, done:done}); };
    renderState = function () {};
    setConnection = function (value) { window.connection = value; };
    restoreFeedFocus = function (focus) { restored.push(focus); };
    loadPage = function (focus) { restored.push(focus); };
    window.testPage = { load:loadTVChannels, card:tvChannelCard, pages:pages, state:state, restore:window.KafeiTVRestoreState };
  }());`);
  vm.runInNewContext(source, { window, document, requests, restored, NodeList: function () {} });
  return { ...window.testPage, requests, restored, content, window };
}

test('TV page loads its own channels and restores focus from the sidebar', () => {
  const h = harness();
  h.state.request = 1;
  h.load(1, 'nav-tv');
  assert.equal(h.requests[0].path, '/api/v2/tv/channels');
  h.requests[0].done(null, { data: { channels: [
    { id: 'cctv5', number: '5', name: 'CCTV-5 体育' },
    { id: 'cctv5plus', number: '5+', name: 'CCTV-5+ 体育赛事' },
    { id: 'weishi-600002475', group: '卫视直播', number: '湖南', name: '湖南卫视' }
  ] } });
  assert.match(h.content.innerHTML, /央视直播/);
  assert.match(h.content.innerHTML, /卫视直播/);
  assert.match(h.content.innerHTML, /CCTV-5 体育/);
  assert.match(h.content.innerHTML, /CCTV-5\+ 体育赛事/);
  assert.match(h.content.innerHTML, /湖南卫视/);
  assert.deepEqual(h.restored, ['nav-tv']);
  assert.equal(h.window.connection, true);
});

test('TV channel card escapes names and routes into the shared player', () => {
  const html = harness().card({ id: 'cctv5', number: '5', name: '<script>bad</script>' });
  assert.match(html, /data-source="tv"/);
  assert.match(html, /data-room="cctv5"/);
  assert.match(html, /&lt;script&gt;bad&lt;\/script&gt;/);
  assert.doesNotMatch(html, /<script>/);
  assert.doesNotMatch(html, /观看直播|tv-channel-action|tv-channel-badge|tv-channel-network|电视直播<\/span>|中央广播电视总台/);
});

test('satellite cards use a compact artwork fallback instead of stretching the station name', () => {
  const html = harness().card({ id: 'weishi-600002475', group: '卫视直播', number: '湖南', name: '湖南卫视' });
  assert.match(html, /class="tv-channel-fallback"[^>]*>卫视<\/span>/);
  assert.doesNotMatch(html, /<strong[^>]*>湖南<\/strong>/);
  assert.match(html, /data-room="weishi-600002475"/);
  assert.match(html, /湖南卫视/);
});

test('satellite cards render the station logo with a compact fallback', () => {
  const html = harness().card({
    id: 'weishi-600002475',
    group: '卫视直播',
    number: '湖南',
    name: '湖南卫视',
    logo: 'https://resources.yangshipin.cn/assets/oms/image/test.png'
  });
  assert.match(html, /class="tv-channel-mark has-logo"/);
  assert.match(html, /class="tv-channel-logo" src="https:\/\/resources\.yangshipin\.cn\/assets\/oms\/image\/test\.png"/);
  assert.match(html, /class="tv-channel-fallback"[^>]*>卫视<\/span>/);
});

test('TV sidebar route is available and restores its saved page and focus', () => {
  const h = harness();
  const html = fs.readFileSync(path.join(__dirname, '../ui/index.html'), 'utf8');
  assert.match(html, /class="nav-item"[^>]*data-page="tv"[^>]*data-focus="nav-tv"/);
  assert.equal(Object.prototype.hasOwnProperty.call(h.pages, 'tv'), true);
  h.restore({ page: 'tv', focused: 'nav-tv' });
  assert.equal(h.state.page, 'tv');
  assert.equal(h.state.focused, 'nav-tv');
  assert.deepEqual(h.restored, ['nav-tv']);
});
