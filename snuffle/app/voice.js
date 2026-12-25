// The voice, with as little waiting as possible. Each phrase comes from the first place that has it:
// the ready base, the ones this phone kept, or ElevenLabs, played while it is still being made and then kept.
const RATE=24000,KEEP=600,STORE='snuffle-voice-1',WAIT=8000;
const tidy=t=>t.replace(/\s+/g,' ').trim();
// whole short phrases, so that they come back: a full stop, a question, a line
export const phrases=t=>(tidy(t).match(/[^.!?…]+(?:[.!?…]+(?=\s|$)|[.!?…]+(?=\S)[^.!?…]*)*[.!?…]*/g)||[]).map(tidy).filter(Boolean);
const bytes=b64=>Uint8Array.from(atob(b64),c=>c.charCodeAt(0));

export class Voice{
  constructor(pass){this.pass=pass;this.run=0;this.speaking=false;this.lag=null;this.base={};this.ready={f:new Map(),m:new Map()};this.playing=[];
    try{this.who=localStorage.getItem('voice')==='m'?'m':'f'}catch{this.who='f'}}
  // from a tap: iPhones only start sound there
  wake(){if(!this.ctx){try{navigator.audioSession.type='playback'}catch{}this.ctx=new(window.AudioContext||window.webkitAudioContext)();this.an=this.ctx.createAnalyser();this.an.fftSize=512;this.an.connect(this.ctx.destination);this.wave=new Uint8Array(512)}
    if(this.ctx.state!=='running')this.ctx.resume()}
  // the base for the voice in use first, then the other
  async load(){for(const v of[this.who,this.who==='f'?'m':'f'])await this.pack(v).catch(()=>{})}
  pack(v){return this.base[v]||=fetch(`a/voice-${v}.json`).then(r=>{if(!r.ok)throw 0;return r.json()}).catch(e=>{delete this.base[v];throw e})}
  use(v){if(v===this.who)return;const mid=this.speaking&&this.at;this.who=v;try{localStorage.setItem('voice',v)}catch{}this.hang();
    if(mid)this.play(mid.rest,mid.dur?Math.min(.95,Math.max(0,(this.ctx.currentTime-mid.t0)/mid.dur)):0)}
  say(text){return this.play(phrases(text),0)}
  stop(){this.run++;this.speaking=false;this.at=null;this.playing.forEach(s=>{s.onended=null;try{s.stop()}catch{}});this.playing=[]}
  level(){if(!this.speaking||!this.an)return 0;this.an.getByteTimeDomainData(this.wave);let s=0;for(const v of this.wave)s+=(v-128)**2;return Math.min(1,Math.max(0,Math.sqrt(s/512)/128*6.5-.04))}

  async play(list,from){
    this.stop();this.wake();const run=this.run,who=this.who,asked=performance.now();if(!list.length)return;this.speaking=true;this.lag=null;
    const got=[];const ask=i=>{if(i<list.length&&!got[i]){got[i]=this.sound(list[i],who);got[i].start()}}; // the next one is fetched while this one plays
    let end=0;
    for(let i=0;i<list.length;i++){ask(i);ask(i+1);let first=true;
      try{for await(const b of got[i]){if(run!==this.run)return;
        const skip=first&&got[i].whole&&!i?b.duration*from:0,t=Math.max(this.ctx.currentTime+.015,end+(first&&i?.12:0)),s=this.ctx.createBufferSource();
        s.buffer=b;s.connect(this.an);s.start(t,skip);this.playing.push(s);s.onended=()=>{this.playing=this.playing.filter(x=>x!==s)};
        if(first){const a={rest:list.slice(i),t0:t-skip,dur:got[i].whole?b.duration:0};setTimeout(()=>{if(run===this.run)this.at=a},Math.max(0,t-this.ctx.currentTime)*1000);if(this.lag===null)this.lag=performance.now()-asked}
        first=false;end=t+b.duration-skip}}
      catch(e){console.warn('voice:',e&&e.message)} // this phrase stays silent, the screen has it
      if(run!==this.run)return}
    await new Promise(r=>setTimeout(r,Math.max(0,end-this.ctx.currentTime)*1000));if(run===this.run){this.speaking=false;this.at=null}}

  // one phrase as a run of audio pieces
  sound(text,who){const me=this,q=[];let wake,done=false,err=null;const push=b=>{q.push(b);wake&&wake()};
    return{whole:false,start(){(async()=>{
        let b=me.ready[who].get(text);
        if(!b){const p=await me.pack(who).catch(()=>({}));if(p[text])b=await me.ctx.decodeAudioData(bytes(p[text]).buffer)}
        if(!b){const kept=await me.kept(text,who);if(kept)b=me.pcm(new Int16Array(kept))}
        if(b){this.whole=true;me.ready[who].set(text,b);if(me.ready[who].size>120)me.ready[who].delete(me.ready[who].keys().next().value);push(b);return}
        await me.stream(text,who,push)})().catch(e=>{err=e}).finally(()=>{done=true;wake&&wake()})},
      async*[Symbol.asyncIterator](){for(;;){while(q.length)yield q.shift();if(done){if(err)throw err;return}await new Promise(r=>wake=r)}}}}
  pcm(i16){const b=this.ctx.createBuffer(1,i16.length,RATE),f=b.getChannelData(0);for(let i=0;i<i16.length;i++)f[i]=i16[i]/32768;return b}

  // --- a line to ElevenLabs: one pass, one phrase ---
  async line(who){const p=await this.pass(),ws=new WebSocket(`${p.url}/v1/text-to-speech/${p.voices[who]}/stream-input?model_id=${p.model}&output_format=pcm_${RATE}&auto_mode=true&inactivity_timeout=180&single_use_token=${encodeURIComponent(p.pass)}`);
    await new Promise((ok,no)=>{ws.onopen=ok;ws.onerror=ws.onclose=()=>no(new Error('no line'));setTimeout(()=>no(new Error('no line in time')),WAIT)});
    ws.send(JSON.stringify({text:' '}));return ws}
  // open one before it is needed (the button goes down): the answer then skips the pass and the handshake
  warm(){if(this.open)return;const o=this.open={who:this.who,line:this.line(this.who)};o.line.then(ws=>{ws.onclose=()=>{if(this.open===o)this.open=null}},()=>{if(this.open===o)this.open=null});setTimeout(()=>{if(this.open===o)this.hang()},150000)}
  hang(){const o=this.open;this.open=null;if(o)o.line.then(ws=>ws.close(),()=>{})}
  async stream(text,who,push){
    let ws;const o=this.open;if(o&&o.who===who){this.open=null;ws=await o.line.catch(()=>null);if(ws&&ws.readyState!==1)ws=null}
    ws||=await this.line(who);
    const all=[];let left=new Uint8Array(0);
    await new Promise((ok,no)=>{let timer;const alive=()=>{clearTimeout(timer);timer=setTimeout(()=>{no(new Error('the line went quiet'));ws.close()},WAIT)};alive();
      ws.onmessage=e=>{alive();const m=JSON.parse(e.data);
        if(m.audio){const n=bytes(m.audio),b=new Uint8Array(left.length+n.length);b.set(left);b.set(n,left.length);const even=b.length&~1;left=b.slice(even);if(even){const i=new Int16Array(b.slice(0,even).buffer);all.push(i);push(this.pcm(i))}}
        if(m.error)no(new Error('the voice refused'));if(m.isFinal){clearTimeout(timer);ok();ws.close()}};
      ws.onclose=()=>{clearTimeout(timer);no(new Error('the line closed early'))};
      ws.send(JSON.stringify({text:text+' ',flush:true}));ws.send(JSON.stringify({text:''}))});
    const n=all.reduce((s,a)=>s+a.length,0);if(!n)throw new Error('no sound came');
    const w=new Int16Array(n);let k=0;for(const a of all){w.set(a,k);k+=a.length}this.keep(text,who,w)}

  // --- the ones kept on this phone ---
  async key(text,who){const h=await crypto.subtle.digest('SHA-256',new TextEncoder().encode(text));return`/snuffle/kept/${who}/`+[...new Uint8Array(h)].map(x=>x.toString(16).padStart(2,'0')).join('')}
  async kept(text,who){try{const r=await(await caches.open(STORE)).match(await this.key(text,who));return r&&await r.arrayBuffer()}catch{}}
  async keep(text,who,i16){try{const c=await caches.open(STORE);await c.put(await this.key(text,who),new Response(i16.buffer));const k=await c.keys();for(const old of k.slice(0,Math.max(0,k.length-KEEP)))await c.delete(old)}catch{}}
  forget(){this.ready={f:new Map(),m:new Map()};try{caches.delete(STORE).catch(()=>{})}catch{}}
}
