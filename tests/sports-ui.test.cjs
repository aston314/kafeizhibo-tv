const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { test } = require('node:test');

function harness() {
  const requests = [], resolved = [], loaded = [];
  const row = { innerHTML: 'old', contains() { return false; }, querySelectorAll() { return []; } };
  const element = { classList: { add() {}, remove() {}, toggle() {} }, addEventListener() {}, querySelectorAll() { return []; }, querySelector() { return row; } };
  const resolution = { hidden: true, textContent: '', attributes: {}, setAttribute(name, value) { this.attributes[name] = value; } };
  const videoRef = { value: null };
  const videoParent = { replaceChild(next) { videoRef.value = next; next.parentNode = videoParent; } };
  function makeVideo() {
    return { parentNode: videoParent, paused: true, removed: [], pause() { this.paused = true; }, removeAttribute(name) { this.removed.push(name); }, load() {}, cloneNode() { return makeVideo(); } };
  }
  videoRef.value = makeVideo();
  const document = { documentElement: { classList: { add() {}, toggle() {} } }, getElementById(id) { return id === 'room-video' ? videoRef.value : id === 'player-resolution' ? resolution : element; },
    querySelector() { return element; }, querySelectorAll() { return []; }, addEventListener() {} };
  const nativeClosed = [], nativeOpened = [];
  const window = { addEventListener() {}, KafeiTVPlayer: { open(...args) { nativeOpened.push(args); }, openWithHeaders(...args) { nativeOpened.push(args); }, close() {}, clearForSwitch(session) { nativeClosed.push(session); } } };
  const source = fs.readFileSync(path.join(__dirname, '../ui/app.js'), 'utf8').replace(/\}\(\)\);\s*$/, `
    get = function (path, params, done) { requests.push({path:path,params:params,done:done}); return {abort:function(){}}; };
    api = function (path, done) { requests.push({path:path,done:done}); };
    loadPage = function (focus) { loaded.push({source:state.source,category:state.category,focus:focus}); };
    showSignalPanel = function () {}; setVideoPlaceholder = function () {};
    var resolvePlayback = selectResolvedSignal;
    selectResolvedSignal = function (index, signals, url) { resolved.push({index:index,url:url}); };
    window.testPage = { state:state, categories:currentCategories, markup:renderCategories,
      discoverHiqiu:loadHiqiuCategories, bind:bindFilterButtons, select:selectSignal, resolve:resolvePlayback, card:matchCard, watchLogos:watchTeamLogos,
      section:section, empty:emptyState, handleNativePlaybackEvent:handleNativePlaybackEvent,
      video:function () { return videoRef.value; }, nativeClosed:nativeClosed, nativeOpened:nativeOpened, window:window, resolution:resolution };
  }());`);
  vm.runInNewContext(source, { window, document, requests, resolved, loaded, nativeClosed, nativeOpened, videoRef, resolution, NodeList: function () {} });
  return { ...window.testPage, row, requests, resolved, loaded };
}

test('local HD HLS URLs become absolute before Android playback', () => {
  const h = harness();
  h.window.location = { protocol: 'http:', host: '127.0.0.1:12345' };
  h.state.room = { source: 'tv', title: 'CCTV-13 新闻', signalRequest: 42 };
  h.resolve(0, [{}], '/media/cctv/session/manifest', 'hls-local', 42);
  assert.equal(h.nativeOpened[0][0], 'http://127.0.0.1:12345/media/cctv/session/manifest');
  assert.equal(h.nativeOpened[0][2], 42);
});

test('Hiqiu gets league filters from its source adapter and keeps them horizontally browsable', () => {
  const h = harness(); h.state.source = 'hiqiu'; h.discoverHiqiu(); h.discoverHiqiu();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].path, '/api/v2/categories');
  assert.equal(h.requests[0].params.source, 'hiqiu');
  h.requests[0].done(null, { data: { categories: [
    { id: 'all', label: '全部' }, { id: 'hot', label: '热门' },
    { id: 'football', label: '足球' }, { id: 'basketball', label: '篮球' },
    { id: 'league:英超', label: '英超' }, { id: 'league:NBA', label: 'NBA' }
  ] } });
  assert.ok(h.categories().some(c => c.id === 'league:英超'));
  assert.ok(h.markup().includes('sports-category-row is-scrollable'));
  assert.ok(h.markup().includes('data-category="league:英超"'));
});

test('switching from a Hiqiu-only filter resets it, but common all selection survives', () => {
  const h = harness(); let click;
  const chip = { getAttribute(name) { return name === 'data-filter' ? 'source' : name === 'data-source' ? 'kafei' : 'source-kafei'; }, addEventListener(type, handler) { click = handler; } };
  h.bind({ querySelectorAll() { return [chip]; } });
  h.state.source = 'hiqiu'; h.state.category = 'league:NBA'; click();
  assert.equal(h.loaded[0].category, 'all'); assert.equal(h.loaded[0].source, 'kafei');
  h.state.source = 'hiqiu'; h.state.category = 'all'; click(); assert.equal(h.loaded[1].category, 'all');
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

test('Hiqiu playback carries the required language header to WebView HLS and Media3', () => {
  const h = harness(), signals = [{ name: '直播', resolve: '/fresh-stream' }];
  h.state.room = { source: 'hiqiu', title: '英超', signalRequest: 17 };
  const headers = [];
  h.window.Hls = function (options) {
    this.options = options; this.loadSource = function () {}; this.attachMedia = function () {}; this.on = function () {};
  };
  h.window.Hls.isSupported = () => true;
  h.window.Hls.Events = { MANIFEST_PARSED: 'parsed', ERROR: 'error' };
  const nativePlayer = h.window.KafeiTVPlayer;
  h.window.KafeiTVPlayer = null;
  h.resolve(0, signals, 'https://media.example/live.m3u8', 'hls', 17);
  h.state.hls.options.xhrSetup({ setRequestHeader(name, value) { headers.push([name, value]); } });
  assert.deepEqual(headers, [['Accept-Language', 'zh-CN,zh;q=0.9']]);

  h.window.KafeiTVPlayer = nativePlayer;
  h.state.room.native = true;
  h.resolve(0, signals, 'https://media.example/live.m3u8', 'hls', 17);
  assert.equal(h.nativeOpened.length, 1);
  assert.deepEqual(JSON.parse(h.nativeOpened[0][3]), { 'Accept-Language': 'zh-CN,zh;q=0.9' });
});

test('single event cards show their title without a fabricated opponent and preserve sport/date', () => {
  const html = harness().card({ id: 'event-1', source: 'kafei', title: 'Day 4 <Final>', event: true,
    sport_type: 'so-other', match_date: 1796202000000, status: 'live' }, 'live');
  assert.ok(html.includes('event-title">Day 4 &lt;Final&gt;'));
  assert.ok(html.includes('event-art-mark" aria-hidden="true">其他体育</span>'));
  assert.doesNotMatch(html, /主队|客队|<span class="score">/);
  assert.ok(html.includes('data-api-sport="so-other"')); assert.ok(html.includes('data-api-date="1796202000000"'));
});

test('team cards share generated diagonal artwork and place available logos above the team rows', () => {
  const item = { id: 'sample-match', source: 'kafei', title: '联赛 主队 vs 客队', league_name: '联赛',
    sport: '足球', home_team: '主队', away_team: '客队', home_team_logo: '/home.png',
    away_team_logo: '/away.png', home_score: 0, away_score: 2, status: 'live',
    start_time: '2026-12-13T10:00:00Z', cover: 'https://images.example/old-poster.jpg' };
  const h = harness();
  const html = h.card(item, 'live');
  const artStart = html.indexOf('<div class="card-art');
  const infoStart = html.indexOf('<div class="card-info"');
  const art = html.slice(artStart, infoStart);
  const info = html.slice(infoStart);
  assert.match(art, /class="card-art has-team-logos"/);
  assert.match(art, /data-palette="[0-7]"/);
  assert.match(art, /art-emblem-home"><img class="art-team-logo" src="https:\/\/kafeizhibo\.cc\/home\.png"/);
  assert.match(art, /art-emblem-away"><img class="art-team-logo" src="https:\/\/kafeizhibo\.cc\/away\.png"/);
  assert.doesNotMatch(art, /old-poster\.jpg/);
  assert.match(info, /team-name-text">主队/); assert.match(info, /team-name-text">客队/);
  assert.match(info, /<span class="score">0<\/span>/); assert.match(info, /<span class="score">2<\/span>/);
  assert.doesNotMatch(info, /<img|home\.png|away\.png/);
  assert.equal(html, h.card(item, 'live'));
});

test('empty feed lists show a centered sports icon and a specific empty message', () => {
  const h = harness();
  const html = h.section('正在直播', [], 'live');
  assert.match(html, /class="empty-state"/);
  assert.match(html, /class="empty-state-icon" viewBox="0 0 96 96"/);
  assert.match(html, /暂无内容/);
  assert.match(html, /当前没有正在直播的赛事/);
  assert.doesNotMatch(html, /section-head|card-grid/);
  assert.match(h.empty('暂无频道', '当前没有可用频道。', false, true), /data-action="retry"/);
});

test('source-specific logos and incomplete records render without invented values', () => {
  const h = harness();
  const hiqiu = h.card({ id: 'hiqiu-match', source: 'hiqiu', home_team: '甲', away_team: '乙',
    home_team_logo: 'https://img.hiqiu.example/a.png', away_team_logo: '/b.png',
    status: 'upcoming', start_time: '2026-12-13T10:00:00Z' }, 'match');
  assert.match(hiqiu, /https:\/\/img\.hiqiu\.example\/a\.png/);
  assert.match(hiqiu, /https:\/\/hiqiu\.app\/b\.png/);
  assert.match(hiqiu, /即将开始/);
  assert.doesNotMatch(hiqiu, /<span class="score">/);

  const kafei = h.card({ id: 'kafei-match', source: 'kafei', home_team: 'Home', away_team: 'Away',
    home_team_logo: 'https://img.kafei.example/a.png', away_team_logo: '/b.png', status: 'live' }, 'live');
  assert.match(kafei, /https:\/\/img\.kafei\.example\/a\.png/);
  assert.match(kafei, /https:\/\/kafeizhibo\.cc\/b\.png/);
  assert.doesNotMatch(kafei, /<span class="score">|card-caption|art-meta/);

  const sparse = h.card({ id: 'sparse', source: 'hiqiu', status: 'unknown' }, 'live');
  assert.doesNotMatch(sparse, /主队|客队|即将开始|直播中|已结束|undefined|<span class="score">|card-caption/);
});

test('team emblem rings appear together with decoded logos and disappear on image failure', async () => {
  const h = harness();
  const listeners = {};
  const classes = new Set();
  const emblem = { style: { display: '' }, classList: { add(name) { classes.add(name); }, contains(name) { return classes.has(name); } } };
  let decodeLogo;
  const image = { complete: false, naturalWidth: 0, style: {}, parentNode: emblem,
    addEventListener(name, callback) { listeners[name] = callback; },
    decode() { return new Promise(resolve => { decodeLogo = resolve; }); } };
  h.watchLogos({ querySelectorAll() { return [image]; } });
  assert.equal(classes.has('is-loaded'), false);
  image.naturalWidth = 48; listeners.load();
  assert.equal(classes.has('is-loaded'), false);
  decodeLogo();
  await Promise.resolve();
  assert.equal(classes.has('is-loaded'), true);

  const brokenEmblemClasses = new Set();
  const brokenEmblem = { style: { display: '' }, classList: { add(name) { brokenEmblemClasses.add(name); }, contains(name) { return name === 'art-emblem'; } } };
  const brokenListeners = {};
  const brokenImage = { complete: false, naturalWidth: 0, style: {}, parentNode: brokenEmblem,
    addEventListener(name, callback) { brokenListeners[name] = callback; } };
  h.watchLogos({ querySelectorAll() { return [brokenImage]; } });
  brokenListeners.error();
  assert.equal(brokenEmblem.style.display, 'none');
});

test('source filters omit all sources and match cards keep routing data without a source badge', () => {
  const h = harness();
  const filters = h.markup();
  assert.doesNotMatch(filters, /全部来源|data-source="all"/);
  assert.doesNotMatch(filters, /filter-group-label|>来源<|>分类</);
  assert.match(filters, /data-filter="category" data-category="all"/);
  assert.match(filters, /data-source="kafei"/); assert.match(filters, /data-source="hiqiu"/); assert.doesNotMatch(filters, /data-source="raket"|Raket TV/);
  const html = h.card({ id: 'match-1', source: 'hiqiu', source_label: '嗨球直播', home_team: '主队', away_team: '客队' }, 'live');
  assert.match(html, /data-source="hiqiu"/);
  assert.doesNotMatch(html, /card-source|嗨球直播/);
});

test('switching a signal clears the old native and web video before resolving the new URL', () => {
  const h = harness();
  const signals = [{ resolve: '/new-stream' }];
  const oldVideo = h.video();
  h.resolution.hidden = false;
  h.resolution.textContent = '1920 × 1080';
  let hlsDestroyed = 0;
  h.state.hls = { destroy() { hlsDestroyed += 1; } };
  h.state.room = { native: true, playing: true, signals: signals };
  h.select(0, signals);
  assert.equal(h.state.room.native, false);
  assert.equal(h.state.room.playing, false);
  assert.equal(h.nativeClosed.length, 1);
  assert.notEqual(h.video(), oldVideo);
  assert.deepEqual(oldVideo.removed, ['src']);
  assert.equal(hlsDestroyed, 1);
  assert.equal(h.resolution.hidden, true);
  assert.equal(h.resolution.textContent, '');
  assert.equal(h.requests[0].path, '/new-stream');
});

test('native player reports the active video resolution and ignores stale sessions', () => {
  const h = harness();
  h.state.room = { native: true, nativeSession: 12 };
  h.handleNativePlaybackEvent('video-size', '1920x1080', 11);
  assert.equal(h.resolution.hidden, true);
  h.handleNativePlaybackEvent('video-size', '1920x1080', 12);
  assert.equal(h.resolution.hidden, false);
  assert.equal(h.resolution.textContent, '1920 × 1080');
  assert.equal(h.resolution.attributes['aria-label'], '视频分辨率 1920×1080');
});


test('primary source and secondary sport selection are independent semantic controls', () => {
  const h = harness();
  const html = h.markup();
  assert.match(html, /source-chip focusable is-selected" aria-pressed="true" data-filter="source" data-source="kafei"/);
  assert.match(html, /aria-pressed="false" data-filter="source" data-source="hiqiu"/);
  assert.match(html, /aria-pressed="true" data-filter="category" data-category="all"/);
  h.state.source='hiqiu'; h.state.category='basketball';
  const next=h.markup();
  assert.match(next,/aria-pressed="true" data-filter="source" data-source="hiqiu"/);
  assert.match(next,/aria-pressed="true" data-filter="category" data-category="basketball"/);
});

test('saved retired Raket source falls back to coffee without reopening a retired room', () => {
  const h = harness();
  h.window.KafeiTVRestoreState({page:'live', source:'raket', category:'6', focused:'source-raket', room:{source:'raket',roomId:'123',kind:'live'}});
  assert.equal(h.state.source,'kafei'); assert.equal(h.state.category,'all');
  assert.equal(h.loaded[0].focus,'nav-live'); assert.equal(h.state.room,null);
  assert.doesNotMatch(h.markup(),/Raket TV|source-raket/);
});

test('page title is anchored independently of category rows', () => {
  const html = fs.readFileSync(path.join(__dirname, '../ui/index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../ui/app.css'), 'utf8');
  assert.equal((html.match(/id="page-title"/g) || []).length, 1);
  assert.match(css, /h1\s*\{[^}]*align-self:flex-start/);
  assert.match(css, /\.sports-category-row\.is-scrollable\s*\{[^}]*overflow-x:auto/);
});
