import{Voice,spoken}from'./voice.js';
import{Ear,Line}from'./talk.js';
const $=id=>document.getElementById(id),el=(t,x,c)=>{const e=document.createElement(t);if(x)e.textContent=x;if(c)e.className=c;return e};
const UA=navigator.userAgent,IOS=/iPhone|iPad/.test(UA);
const BIO=/iPhone/.test(UA)?'Face ID':/iPad|Macintosh/.test(UA)?'Touch ID':'face or finger';
const PASSKEYS=!!window.PublicKeyCredential;
document.querySelectorAll('.bio').forEach(e=>e.textContent=BIO);
const home=matchMedia('(display-mode: standalone)').matches||navigator.standalone;
$('home-first').hidden=!IOS||!!home;

let now={step:''},busy=false;

// --- the face ---
const mood={mode:'idle',mouth:0,x:0,y:0,still:matchMedia('(prefers-reduced-motion: reduce)').matches};
(async()=>{try{
  const{makeHead,T}=await import('./head.js'),c=$('face'),r=new T.WebGLRenderer({canvas:c,antialias:true,alpha:true});
  const sc=new T.Scene(),cam=new T.PerspectiveCamera(20,1,.1,50),head=makeHead();sc.add(head);cam.position.z=8.5;
  const size=()=>{const w=c.clientWidth,h=c.clientHeight;if(!w||!h)return;r.setPixelRatio(Math.min(devicePixelRatio,3));r.setSize(w,h,false);cam.aspect=w/h;cam.fov=2*Math.atan(1.5/Math.min(1,w/h)/8.5)*180/Math.PI;cam.updateProjectionMatrix()};
  new ResizeObserver(size).observe(c);size();
  addEventListener('pointermove',e=>{mood.x=e.clientX/innerWidth*2-1;mood.y=1-e.clientY/innerHeight*2});
  addEventListener('pointerup',e=>{if(e.pointerType==='touch')mood.x=mood.y=0});
  let last=performance.now();const frame=n=>{const dt=Math.min(.05,(n-last)/1000);last=n;mood.mouth=voice.level();mood.mode=ear?'listen':voice.speaking?'speak':busy||sending||waiting()?'think':'idle';head.userData.tick(n/1000,dt,mood);r.render(sc,cam);requestAnimationFrame(frame)};requestAnimationFrame(frame);
}catch(e){console.error(e);$('face').hidden=true}})(); // no 3D here: the lock works without it

// --- the server ---
class Refused extends Error{constructor(a){super(a.error||'That did not work.');this.again=a.again}}
async function call(path,body){
  const o=body===undefined?{}:{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)};
  let r;try{r=await fetch('api/'+path,o)}catch{throw new Error('No connection. Try again.')}
  const a=await r.json().catch(()=>({}));if(!r.ok)throw new Refused(a);return a}

// --- the voice ---
const voice=new Voice(()=>call('voice',{}));

// --- talking ---
let ear=null,sending=false,lines=0,loop=0,held=0,lamp=null;
const line=new Line(call);
const last=()=>line.list.findLastIndex(m=>m.kind==='ask'||m.kind==='yes'||m.kind==='no');
// asked, and the last word on it is still to come (an hour at most)
const waiting=()=>{const i=last();return i>=0&&Date.now()-new Date(line.list[i].at)<36e5&&!line.list.slice(i+1).some(m=>m.kind==='note'||m.kind==='say'&&!m.more)};
const links=t=>{const p=el('p');for(const s of t.split(/(https:\/\/[^\s<>"')]+[^\s<>"').,;:!?])/)){if(/^https:\/\//.test(s)){const a=el('a',s.replace(/^https:\/\/(www\.)?/,''));a.href=s;a.target='_blank';a.rel='noopener noreferrer';p.append(a)}else p.append(s)}return p};
// the whole answer, the same on the screen and in the voice: the short line first, unless the rest holds it already
const whole=t=>[(t.show||'').includes(t.say)?'':t.say,t.show].filter(Boolean);
function one(m){
  if(m.kind==='ask')return el('p',m.text.say,'me');
  if(m.kind==='yes'||m.kind==='no')return line.list.some(x=>x.n===m.for)&&el('p',m.kind==='yes'?'Go ahead':'No','me');
  if(m.kind==='note')return el('p',m.note,'note');
  const d=el('div');d.append(links(whole(m.text).concat(m.text.quiet||[]).join('\n')));
  if(m.wait&&!line.list.some(x=>x.for===m.n)&&Date.now()-new Date(m.at)<36e5){const b=el('div','','yes'),n=el('button','No','quiet'),y=el('button','Go ahead','main');
    n.onclick=()=>act(()=>call('answer',{n:m.n,yes:false}));y.onclick=()=>{voice.wake();act(()=>big('answer',{n:m.n,yes:true}))};b.append(n,y);d.append(b)}
  return d}
function draw(){
  const l=line.list;let i=l.findLastIndex(m=>m.kind==='ask');if(i<0)i=0;
  $('old').replaceChildren(...l.slice(0,i).map(one).filter(Boolean));$('before').hidden=!$('old').firstChild;
  $('talk').replaceChildren(...l.slice(i).map(one).filter(Boolean));
  const w=waiting();if(w&&!lamp)lamp=navigator.wakeLock?.request('screen').catch(()=>null);if(!w&&lamp){lamp.then(x=>x?.release());lamp=null} // the screen stays on until the answer is there
  button()}
const button=()=>{const b=$('mic');b.classList.toggle('on',!!ear);$('mic-text').textContent=ear?(held?'Let go to send':'Tap to send'):voice.speaking?'Tap to stop':sending?'One moment':'Hold to talk';$('wave').hidden=!ear;if(ear&&!riding){riding=true;bars=[];requestAnimationFrame(ride)}};
// The waveform in the button while it listens: a bar every 50 ms, new ones come in on the right.
let riding=false,bars=[],peak=0,beat=0;
function ride(n){
  if(!ear){riding=false;return}
  const c=$('wave'),w=c.clientWidth,h=c.clientHeight,d=Math.min(devicePixelRatio,3),g=c.getContext('2d');
  if(!bars.length){beat=n;peak=0}
  peak=Math.max(peak,ear.level());if(!bars.length||n-beat>=50){beat=n-beat>=100?n:bars.length?beat+50:n;bars.push(peak);peak=0;if(bars.length>200)bars.shift()}
  if(c.width!==Math.round(w*d)||c.height!==Math.round(h*d)){c.width=Math.round(w*d);c.height=Math.round(h*d)}
  g.setTransform(d,0,0,d,0,0);g.clearRect(0,0,w,h);g.fillStyle='#fff';
  const slide=mood.still?0:(n-beat)/50*6;
  for(let i=0,x=w-3;x-slide>-3;i++,x-=6){const X=x-slide,t=Math.max(3,(bars[bars.length-1-i]||0)*h);g.globalAlpha=Math.max(0,Math.min(1,(X+3)/36,(w-X)/12));g.beginPath();g.roundRect(X,(h-t)/2,3,t,1.5);g.fill()}
  requestAnimationFrame(ride)}
setInterval(button,200);
const heard=()=>{try{return+localStorage.getItem('heard')||0}catch{return 0}},hear=n=>{try{localStorage.setItem('heard',Math.max(n,heard()))}catch{}};
// speaks all that is new, one after the other; what comes while it is speaking waits its turn
function tell(){
  if(ear)return; // kept for when the button is let go
  const n=line.list.filter(m=>m.n>heard()&&(m.kind==='say'||m.kind==='note'));if(line.last)hear(line.last);
  if(!n.length||!voice.ctx||voice.ctx.state!=='running')return;
  for(const m of n){if(m.kind==='note'){aloud(m.note);continue}
    aloud(whole(m.text).map(spoken).join(' ')+(m.wait?' Shall I go ahead?':''))}}
let queue=[],reading=0;
async function aloud(t){
  queue.push(t);if(reading)return;const me=reading=Date.now()+Math.random();
  while(queue.length&&me===reading){await voice.say(queue.shift());while(voice.speaking&&me===reading)await new Promise(r=>setTimeout(r,100))}
  if(me===reading)reading=0}
const hush=()=>{queue=[];reading=0;voice.stop()};
async function listen(){ // one loop at a time, while the screen is on
  const me=++loop;let quick=true;line.drawn=false;
  while(me===loop&&now.step==='in'&&!document.hidden){
    try{if(!line.key)await line.open();const n=await line.news(quick);if(me!==loop)return;lines=0;quick=false;if(n.length||!line.drawn){const more=line.drawn;line.drawn=true;draw();if(more)$('talk').lastElementChild?.scrollIntoView({block:'nearest',behavior:'smooth'});tell()}}
    catch(e){if(me!==loop)return;if(e instanceof Refused){loop++;look();return}await new Promise(r=>setTimeout(r,Math.min(15000,1000*2**lines++)))}}}
async function send(text){
  sending=true;say();button();
  try{await line.send(text);voice.say('On it.');return true}catch(e){say(e.message);voice.say(e instanceof Refused?spoken(e.message):'There is no connection.')}finally{sending=false;button()}}
async function press(){
  voice.wake();if(voice.speaking||reading){hush();button();return}if(sending||busy)return;
  say();const me=ear=new Ear(()=>call('voice',{hear:true}));held=Date.now();button();voice.warm();clearTimeout(press.end);press.end=setTimeout(()=>{if(ear===me)release()},120000);
  try{await me.start(t=>{if(ear===me)say(t)})}catch(e){if(ear===me)ear=null;say(e.message);button()}}
async function release(){
  const me=ear;if(!me)return;ear=null;held=0;sending=true;button();let t='';
  try{t=await me.stop();say()}catch(e){say(e.message);sending=false;button();return}
  sending=false;if(t)await send(t);else{say('I did not hear anything.');voice.say('I could not hear you.');button()}}
{const b=$('mic');let mine=false;
  b.onpointerdown=e=>{if(e.button)return;e.preventDefault();if(ear){mine=false;release();return}try{b.setPointerCapture(e.pointerId)}catch{}mine=true;press()};
  // held: letting go sends. A short tap: it listens until the next tap
  b.onpointerup=b.onpointercancel=()=>{if(!mine||!ear)return;mine=false;if(Date.now()-held>450&&ear.state==='on')release();else{held=0;button()}};
  b.onclick=e=>{if(e.detail===0){ear?release():press().then(()=>{held=0;button()})}}; // keyboard and VoiceOver
  b.oncontextmenu=e=>e.preventDefault()}
{const f=$('type');f.text.oninput=()=>$('go').hidden=!f.text.value.trim();
  f.onsubmit=async e=>{e.preventDefault();const t=f.text.value.trim();if(!t||sending)return;voice.wake();if(await send(t)){f.text.value='';$('go').hidden=true;f.text.blur()}}}

// --- Face ID and Touch ID ---
const bin=s=>Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0));
const txt=b=>btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');
const ids=l=>(l||[]).map(c=>({...c,id:bin(c.id)}));
async function faceOpen(){
  const{publicKey:p}=await call('face',{});
  const c=await navigator.credentials.get({publicKey:{...p,challenge:bin(p.challenge),allowCredentials:ids(p.allowCredentials)}}),a=c.response;
  return call('face/done',{id:c.id,rawId:txt(c.rawId),type:c.type,clientExtensionResults:c.getClientExtensionResults(),response:{clientDataJSON:txt(a.clientDataJSON),authenticatorData:txt(a.authenticatorData),signature:txt(a.signature),userHandle:a.userHandle?txt(a.userHandle):undefined}})}
async function faceAdd(){
  const{publicKey:p}=await call('face/add',{});let c;
  try{c=await navigator.credentials.create({publicKey:{...p,challenge:bin(p.challenge),user:{...p.user,id:bin(p.user.id)},excludeCredentials:ids(p.excludeCredentials)}})}
  catch(e){if(e.name==='InvalidStateError')return faceOpen();throw e} // the passkey came here through iCloud: use it
  const a=c.response;
  return call('face/add/done',{id:c.id,rawId:txt(c.rawId),type:c.type,clientExtensionResults:c.getClientExtensionResults(),response:{clientDataJSON:txt(a.clientDataJSON),attestationObject:txt(a.attestationObject),transports:a.getTransports?a.getTransports():[]}})}

// --- the screen ---
const say=t=>{$('msg').textContent=t||''};
function show(s){
  const moved=s.step!==now.step;now=s;
  document.querySelectorAll('[data-step]').forEach(e=>e.hidden=e.dataset.step!==s.step);
  if(moved){say(PASSKEYS||s.step==='off'?'':'This browser has no '+BIO+'.');$('setup').code.value='';$('made').hidden=true;$('code').textContent=''}
  if(s.step==='new'){voice.forget();line.forget()} // taken out: nothing it said stays here
  if(s.step!=='in'){hush();ear?.close();ear=null;loop++;line.drawn=false;$('talk').replaceChildren();$('old').replaceChildren();if(moved){line.last=0;line.list=[]}}else if(moved){voice.load();listen()}
  if(s.step==='locked')$('who').textContent=s.user;
  if(s.step==='in'){$('add').hidden=!s.boss;
    $('phones').replaceChildren(...s.phones.map(p=>{const l=el('li'),d=el('div'),b=el('button','Remove');d.append(el('b',p.name+(p.here?' (this one)':'')),el('span',(s.boss?p.user+', ':'')+p.added));b.setAttribute('aria-label',`Remove ${p.name}, ${p.user}`);b.disabled=busy;b.onclick=()=>act(()=>big(`phones/${p.id}/remove`,{}));l.append(d,b);return l}))}}
// a big step wants a check made just now
async function big(path,body){try{return await call(path,body)}catch(e){if(!e.again)throw e;await faceOpen();return call(path,body)}}
async function act(f){
  if(busy)return;busy=true;say();document.querySelectorAll('button').forEach(b=>b.disabled=true);
  try{const s=await f();if(s.step)show(s)}catch(e){say(e.name==='NotAllowedError'?'Not opened. Try again.':e.message)}
  finally{busy=false;document.querySelectorAll('button').forEach(b=>b.disabled=false)}}
const form=(id,f)=>$(id).addEventListener('submit',e=>{e.preventDefault();const v=Object.fromEntries(new FormData(e.target));act(()=>f(v))});
form('setup',v=>call('setup',{code:v.code}));
form('add',async v=>{const a=await big('code',{user:v.user});$('code').textContent=a.code;$('made').hidden=false;return a});
$('face-open').onclick=()=>{voice.wake();act(faceOpen)};$('face-add').onclick=()=>act(faceAdd);$('lock').onclick=()=>act(()=>call('lock',{}));
const look=async()=>{if(busy||document.hidden)return;try{const s=await call('state');if(!busy)show(s)}catch{if(!now.step||now.step==='off')show({step:'off'})}};
$('retry').onclick=look;document.addEventListener('visibilitychange',async()=>{if(document.hidden){loop++;ear?.close();ear=null;lamp=null;return}const was=now.step;await look();if(was==='in'&&now.step==='in')listen()});setInterval(()=>{if(now.step==='in')look()},20000);look();
