const test = require('node:test');
const assert = require('node:assert/strict');
const { create } = require('../ui/feed-pager.js');

function harness(sources = ['sourceA', 'kafei']) {
  const requests = [], events = [], cards = [];
  const pager = create({
    sources,
    request(source, page, cursor, done) {
      const request = { source, page, cursor, done, aborted: false, answered: false };
      requests.push(request);
      return { abort() { request.aborted = true; } };
    },
    onChange(event) { events.push(event); cards.push(...event.items); }
  });
  function reply(source, data, error) {
    const request = requests.find(r => r.source === source && !r.answered);
    assert.ok(request, 'expected an outstanding request for ' + source);
    request.answered = true; request.done(error || null, data);
  }
  return { pager, requests, events, cards, reply };
}
function data(source, ids, hasMore = false, cursor = '') {
  return { items: ids.map(id => ({ source, id, room_id: String(id) })), hasMore, nextCursor: cursor, sources: { [source]: { status: 'ok' } } };
}

test('Raket pages remain usable while all three other sources are pending or failed', () => {
  const h = harness(['sourceA', 'kafei', 'hiqiu', 'raket']); h.pager.start();
  h.reply('raket', data('raket', ['one'], true));
  assert.deepEqual(h.cards.map(c => c.source + ':' + c.id), ['raket:one']);
  h.pager.loadMore();
  assert.equal(h.requests.at(-1).source, 'raket'); assert.equal(h.requests.at(-1).page, 2);
  h.reply('raket', data('raket', ['two']));
  h.reply('kafei', null, new Error('HTTP 502'));
  h.pager.retry('kafei');
  assert.deepEqual(h.cards.map(c => c.id), ['one', 'two']);
  assert.equal(h.requests.filter(r => r.source === 'raket').length, 2);
  h.pager.abort(); assert.ok(h.requests.filter(r => !r.answered).every(r => r.aborted));
});

test('fast source becomes usable before the slow source finishes', () => {
  const h = harness(); h.pager.start();
  assert.deepEqual(h.requests.map(r => r.source), ['sourceA', 'kafei']);
  h.reply('sourceA', data('sourceA', [1, 2]));
  assert.deepEqual(h.cards.map(c => c.source), ['sourceA', 'sourceA']);
  assert.equal(h.pager.snapshot().loading, true);
  h.reply('kafei', data('kafei', [3]));
  assert.deepEqual(h.cards.map(c => c.id), [1, 2, 3]);
  assert.equal(h.pager.snapshot().loading, false);
});

test('pagination uses each source cursor and never waits for another source', () => {
  const h = harness(); h.pager.start();
  h.reply('sourceA', data('sourceA', [1], true, 'sourceA-next'));
  h.pager.loadMore(); h.pager.loadMore();
  assert.deepEqual(h.requests.map(r => [r.source, r.page, r.cursor]), [['sourceA', 1, ''], ['kafei', 1, ''], ['sourceA', 2, 'sourceA-next']]);
  h.reply('sourceA', data('sourceA', [2]));
  h.reply('kafei', data('kafei', [3], true, 'kafei-next'));
  h.pager.loadMore();
  assert.deepEqual(h.requests.at(-1).source, 'kafei');
  assert.deepEqual(h.requests.at(-1).cursor, 'kafei-next');
  h.reply('kafei', data('kafei', [4]));
  h.pager.loadMore();
  assert.equal(h.requests.length, 4);
  assert.deepEqual(h.cards.map(c => c.id), [1, 2, 3, 4]);
});

test('retry only repeats the failed source and page, preserving healthy cards', () => {
  const h = harness(); h.pager.start();
  h.reply('sourceA', data('sourceA', [1], true, 'cursor-2'));
  h.reply('kafei', null, new Error('HTTP 502'));
  h.pager.loadMore();
  h.reply('sourceA', null, new Error('timeout'));
  const healthyCard = h.cards[0];
  h.pager.retry('sourceA');
  assert.equal(h.pager.snapshot().states.sourceA.retrying, true);
  assert.deepEqual(h.requests.at(-1).page, 2);
  assert.deepEqual(h.requests.at(-1).cursor, 'cursor-2');
  h.reply('sourceA', data('sourceA', [2]));
  h.pager.retry('kafei');
  assert.deepEqual(h.requests.at(-1).page, 1);
  assert.equal(h.requests.filter(r => r.source === 'sourceA').length, 3);
  h.reply('kafei', data('kafei', [3]));
  assert.equal(h.cards[0], healthyCard);
  assert.equal(h.pager.snapshot().failed, false);
  assert.deepEqual(h.cards.map(c => c.id), [1, 2, 3]);
});

test('canceled pages abort both requests and ignore late success or failure', () => {
  const h = harness(); h.pager.start(); const count = h.events.length;
  h.pager.abort();
  assert.ok(h.requests.every(r => r.aborted));
  h.reply('sourceA', data('sourceA', [1]));
  h.reply('kafei', null, new Error('aborted'));
  h.pager.loadMore(); h.pager.retry('kafei');
  assert.equal(h.events.length, count);
  assert.equal(h.cards.length, 0);
  assert.equal(h.requests.length, 2);
});

test('same-source overlap is deduplicated but matching IDs across sources remain separate', () => {
  const h = harness(); h.pager.start();
  h.reply('sourceA', data('sourceA', [1, 2], true));
  h.reply('kafei', data('kafei', [1]));
  h.pager.loadMore(); h.reply('sourceA', data('sourceA', [2, 3]));
  assert.deepEqual(h.cards.map(c => c.source + ':' + c.id), ['sourceA:1', 'sourceA:2', 'kafei:1', 'sourceA:3']);
});

test('empty or repeated pages stop automatic pagination', () => {
  const h = harness(); h.pager.start();
  h.reply('sourceA', data('sourceA', [], true));
  h.reply('kafei', data('kafei', [1], true));
  h.pager.loadMore(); h.reply('kafei', data('kafei', [1], true));
  h.pager.loadMore();
  assert.equal(h.requests.length, 3);
  assert.equal(h.pager.snapshot().hasMore, false);
});

test('an unchanged cursor cannot loop and one empty source does not hide another', () => {
  const h = harness(); h.pager.start();
  h.reply('sourceA', data('sourceA', [1], true, 'same'));
  h.reply('kafei', data('kafei', []));
  h.pager.loadMore(); h.reply('sourceA', data('sourceA', [2], true, 'same'));
  h.pager.loadMore();
  assert.deepEqual(h.cards.map(c => c.id), [1, 2]);
  assert.equal(h.requests.length, 3);
});

test('synchronous request failure does not stop the other source starting', () => {
  const sources = [], events = [];
  const pager = create({ sources: ['sourceA', 'kafei'], request(source, page, cursor, done) { sources.push(source); if (source === 'sourceA') throw new Error('offline'); done(null, data(source, [1])); }, onChange(event) { events.push(event); } });
  pager.start();
  assert.deepEqual(sources, ['sourceA', 'kafei']);
  assert.equal(pager.snapshot().states.sourceA.status, 'error');
  assert.equal(pager.snapshot().states.kafei.status, 'ok');
  assert.equal(events.filter(e => e.items.length).length, 1);
});

test('third source loads independently, retries alone, and leaves both other feeds intact', () => {
  const h = harness(['sourceA', 'kafei', 'hiqiu']);
  h.pager.start();
  assert.deepEqual(h.requests.map(r => r.source), ['sourceA', 'kafei', 'hiqiu']);
  h.reply('sourceA', data('sourceA', [1], true, 'db-next'));
  h.reply('kafei', data('kafei', [2], true, 'kf-next'));
  h.reply('hiqiu', null, new Error('HTTP 502'));
  h.pager.loadMore();
  assert.deepEqual(h.requests.slice(3).map(r => [r.source, r.page, r.cursor]), [
    ['sourceA', 2, 'db-next'], ['kafei', 2, 'kf-next']
  ]);
  h.reply('sourceA', data('sourceA', [3]));
  h.reply('kafei', data('kafei', [4]));
  const before = h.cards.map(card => card.id);
  h.pager.retry('hiqiu');
  assert.deepEqual(h.requests.at(-1).source, 'hiqiu');
  assert.deepEqual(h.requests.at(-1).page, 1);
  assert.deepEqual(h.cards.map(card => card.id), before);
  h.reply('hiqiu', data('hiqiu', [5]));
  assert.deepEqual(h.cards.map(card => card.source + ':' + card.id), [
    'sourceA:1', 'kafei:2', 'sourceA:3', 'kafei:4', 'hiqiu:5'
  ]);
  assert.equal(h.pager.snapshot().failed, false);
});
