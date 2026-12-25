import{Voice}from'./voice.js';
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
  let last=performance.now();const frame=n=>{const dt=Math.min(.05,(n-last)/1000);last=n;mood.mouth=voice.level();mood.mode=busy?'think':voice.speaking?'speak':'idle';head.userData.tick(n/1000,dt,mood);r.render(sc,cam);requestAnimationFrame(frame)};requestAnimationFrame(frame);
}catch(e){console.error(e);$('face').hidden=true}})(); // no 3D here: the lock works without it

// --- the server ---
class Refused extends Error{constructor(a){super(a.error||'That did not work.');this.again=a.again}}
async function call(path,body){
  const o=body===undefined?{}:{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)};
  let r;try{r=await fetch('api/'+path,o)}catch{throw new Error('No connection. Try again.')}
  const a=await r.json().catch(()=>({}));if(!r.ok)throw new Refused(a);return a}

// --- the voice ---
const voice=new Voice(()=>call('voice',{}));
const marks=()=>document.querySelectorAll('[data-v]').forEach(b=>b.setAttribute('aria-pressed',b.dataset.v===voice.who));marks();
document.querySelectorAll('[data-v]').forEach(b=>b.onclick=()=>{voice.wake();const cut=voice.speaking&&b.dataset.v!==voice.who;voice.use(b.dataset.v);marks();if(!cut)voice.say('This is how I sound.')});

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
  if(s.step==='new')voice.forget(); // taken out: nothing it said stays here
  if(s.step!=='in')voice.stop();else if(moved)voice.load();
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
$('face-open').onclick=()=>act(faceOpen);$('face-add').onclick=()=>act(faceAdd);$('lock').onclick=()=>act(()=>call('lock',{}));
const look=async()=>{if(busy||document.hidden)return;try{const s=await call('state');if(!busy)show(s)}catch{if(!now.step||now.step==='off')show({step:'off'})}};
$('retry').onclick=look;document.addEventListener('visibilitychange',look);setInterval(()=>{if(now.step==='in')look()},5000);look();
