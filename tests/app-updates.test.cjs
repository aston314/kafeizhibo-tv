const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {test} = require('node:test');

function harness() {
  const calls = {due:0, prompt:[], check:0, download:0, install:0, cancel:0}, elements = {};
  let now = 100, status = {supported:true,state:'available',update_available:true,direct_only:false,message:'发现新版本',release_notes:'版本说明'};
  function element(id) {
    if (elements[id]) return elements[id];
    const attrs = {}, classes = new Set();
    return elements[id] = {textContent:'',hidden:false,addEventListener(){},querySelectorAll(){return [];},
      setAttribute(k,v){attrs[k]=v;}, removeAttribute(k){delete attrs[k];},getAttribute(k){return Object.prototype.hasOwnProperty.call(attrs,k)?attrs[k]:null;},
      classList:{add(v){classes.add(v);},remove(v){classes.delete(v);},contains(v){return classes.has(v);},toggle(v,on){if(on)classes.add(v);else classes.delete(v);}}};
  }
  const document = {documentElement:{classList:{add(){}}},hidden:false,activeElement:null,getElementById:element,
    querySelector(q){if(q.includes('check-update'))return element('check');if(q.includes('update-route'))return element('route');if(q.includes('nav-settings'))return element('nav');return element('other');},querySelectorAll(){return [];},addEventListener(){}};
  const window = {setTimeout(){return 1;},clearTimeout(){},addEventListener(){},KafeiUpdate:{
    getStatus(){return JSON.stringify(status);},checkDue(){calls.due++;},setPromptAllowed(v){calls.prompt.push(v);},
    check(){calls.check++;}, download(){calls.download++;}, install(){calls.install++;}, cancel(){calls.cancel++;},setDirectOnly(){}
  }};
  class Clock extends Date {static now(){return now;}}
  const source = fs.readFileSync(path.join(__dirname,'../ui/app.js'),'utf8').replace(/\}\(\)\);\s*$/, `
    window.fixture = {state:state, refresh:readNativeUpdateStatus, canShow:canShowUpdate, check:checkForUpdate, download:openUpdateDownload, markup:settingsMarkup};
  }());`);
  vm.runInNewContext(source,{window,document,Date:Clock,NodeList:function(){}});
  return {calls,elements,element,document,window, ...window.fixture, update(v){status={...status,...v};},time(v){now=v;}};
}

test('known update badge stays through failure, verified current clears both, minute probes are bounded',()=>{
  const h=harness();h.refresh();
  assert.equal(h.calls.due,1);assert.equal(h.element('settings-update-badge').getAttribute('hidden'),null);
  assert.equal(h.element('check').textContent,'检查版本更新');
  h.update({state:'error',message:'检查失败'});h.time(60099);h.refresh();
  assert.equal(h.calls.due,1);assert.equal(h.element('settings-download').classList.contains('is-visible'),true);
  h.time(60100);h.refresh();assert.equal(h.calls.due,2);
  h.update({state:'current',update_available:false});h.refresh();
  assert.equal(h.element('settings-download').classList.contains('is-visible'),false);
  assert.equal(h.element('settings-card-update').getAttribute('hidden'),'');
  assert.equal(h.element('settings-update-badge').getAttribute('hidden'),'');
  assert.equal(h.element('nav').getAttribute('aria-label'),'设置');
});

test('prompt gate blocks playback, settings, support modal, input and background',()=>{
  const h=harness();assert.equal(h.canShow(),true);
  h.state.room={};assert.equal(h.canShow(),false);h.state.room=null;
  h.state.page='settings';assert.equal(h.canShow(),false);h.state.page='home';
  h.state.supportModal=true;assert.equal(h.canShow(),false);h.state.supportModal=false;
  h.document.activeElement={tagName:'INPUT'};assert.equal(h.canShow(),false);h.document.activeElement=null;
  h.document.hidden=true;assert.equal(h.canShow(),false);h.refresh();assert.equal(h.calls.due,0);
  h.document.hidden=false;h.refresh();assert.deepEqual(h.calls.prompt,[true]);
});

test('explicit download, cancellation and separate install clicks retain settings entry',()=>{
  const h=harness();assert.match(h.markup(),/data-action="update-route"/);
  h.refresh();h.check();assert.equal(h.calls.check,1);
  h.download();assert.equal(h.calls.download,1);assert.equal(h.calls.install,0);
  h.update({state:'downloading'});h.download();assert.equal(h.calls.cancel,1);
  h.update({state:'ready'});h.download();assert.equal(h.calls.install,1);
});

test('download action precedes dynamic release text and stays hidden when not available',()=>{
  const h=harness();const html=h.markup();
  assert.ok(html.indexOf('data-focus="settings-check"') < html.indexOf('data-focus="settings-download"'));
  assert.ok(html.indexOf('data-focus="settings-download"') < html.indexOf('id="settings-release-notes"'));
  assert.ok(html.indexOf('data-focus="settings-download"') < html.indexOf('id="settings-status"'));
  h.update({state:'checking',update_available:false});h.refresh();
  assert.equal(h.element('settings-download').classList.contains('is-visible'),false);
  h.update({state:'available',update_available:true});h.refresh();
  assert.equal(h.element('settings-download').classList.contains('is-visible'),true);
});

test('remote focus uses visible settings controls, not their changing geometry',()=>{
  const code=fs.readFileSync(path.join(__dirname,'../ui/app.js'),'utf8');
  const settings=code.slice(code.indexOf("if (current.classList.contains('settings-action')"),code.indexOf("if (current.classList.contains('standings-tab')"));
  assert.match(settings,/visibleFocusables\(content\)/);
  assert.match(settings,/settingsTargets\[settingsIndex \+ 1\]/);
  assert.match(settings,/settingsTargets\[settingsIndex - 1\]/);
  assert.doesNotMatch(settings,/spatialTarget/);
});
