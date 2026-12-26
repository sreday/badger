// Talking: the microphone written down by ElevenLabs, then a locked message to the user's Claude session in the cloud and back.
import{lock,unlock,pair,pub}from'./box.js';
const b64=b=>{let s='';for(const x of new Uint8Array(b))s+=String.fromCharCode(x);return btoa(s)};
const TERMS=['Snuffle','Badger','Galaxy Brain','SREday','LLMday','PLATFORMday','Conf42','cfp.ninja','Reliaburger','Filmforum'];

// One press of the button. Recording starts at once; what is said before the line is open is sent when it opens.
export class Ear{
  constructor(pass){this.pass=pass;this.words='';this.queue=[];this.state='new'}
  async start(on){
    this.on=on;this.state='opening';
    try{navigator.audioSession.type='play-and-record'}catch{}
    this.ctx=new(window.AudioContext||window.webkitAudioContext)(); // before the first wait: still inside the tap
    this.line().catch(e=>{this.fail=e});
    try{this.mic=await navigator.mediaDevices.getUserMedia({audio:{channelCount:1,echoCancellation:true,noiseSuppression:true,autoGainControl:true}})}
    catch(e){this.close();throw new Error(e.name==='NotAllowedError'?'Snuffle may not use the microphone. Allow it in the phone settings.':'No microphone.')}
    if(this.state==='over'){this.close();return}
    await this.ctx.resume();await this.ctx.audioWorklet.addModule('a/mic.js');
    if(this.state==='over'){this.close();return}
    this.node=new AudioWorkletNode(this.ctx,'mic',{numberOfOutputs:1});const src=this.ctx.createMediaStreamSource(this.mic);src.connect(this.node);this.an=this.ctx.createAnalyser();this.an.fftSize=1024;src.connect(this.an);this.node.connect(this.ctx.destination); // silent; some browsers only run what is connected
    this.node.port.onmessage=e=>{if(e.data===null)return this.flushed&&this.flushed();this.send(e.data)};
    this.state='on'}
  async line(){
    const p=await this.pass();if(this.state==='over')return;
    const q=new URLSearchParams({model_id:p.ear,token:p.pass,audio_format:'pcm_16000',commit_strategy:'manual'});TERMS.forEach(t=>q.append('keyterms',t));
    const ws=this.ws=new WebSocket(`${p.url}/v1/speech-to-text/realtime?${q}`);
    this.done=new Promise((ok,no)=>{ws.onmessage=e=>{const m=JSON.parse(e.data);
        if(m.message_type==='session_started'){this.ready=true;this.queue.splice(0).forEach(x=>ws.send(x))}
        else if(m.message_type==='partial_transcript'){this.words=m.text;this.on(m.text)}
        else if(m.message_type==='committed_transcript')ok(m.text);
        else if(m.error)no(new Error(m.message_type==='commit_throttled'?'short':m.message_type==='quota_exceeded'?'ElevenLabs has no credits left. Type it instead.':'The listening line refused. Try again.'))};
      ws.onclose=ws.onerror=()=>no(new Error('The listening line broke. Try again.'))});this.done.catch(()=>{})}
  send(pcm,commit=false){const m=JSON.stringify({message_type:'input_audio_chunk',audio_base_64:b64(pcm.buffer),commit,sample_rate:16000});this.ready?this.ws.readyState===1&&this.ws.send(m):this.queue.push(m)}
  // how loud it is right now, 0 to 1: the real microphone, so a flat line means it hears nothing
  level(){if(!this.an)return 0;const d=this.wave||=new Float32Array(1024);this.an.getFloatTimeDomainData(d);let s=0;for(const v of d)s+=v*v;return Math.min(1,Math.max(0,Math.sqrt(Math.sqrt(s/1024))*1.9-.1))}
  // the words, or '' when there were none
  async stop(){
    if(this.state!=='on'){this.close();return''}
    await Promise.race([new Promise(r=>{this.flushed=r;this.node.port.postMessage(0)}),new Promise(r=>setTimeout(r,300))]);
    this.quiet();this.send(new Int16Array(1600),true);
    const end=Date.now()+10000;while(!this.done&&!this.fail&&Date.now()<end)await new Promise(r=>setTimeout(r,50)); // the line is still opening
    try{if(!this.done)throw this.fail||new Error('The listening line did not open. Try again.');
      return(await Promise.race([this.done,new Promise((_,no)=>setTimeout(()=>this.words?no(new Error('late')):no(new Error('No answer from the listening line. Try again.')),8000))])).trim()}
    catch(e){if(e.message==='short')return'';if(this.words)return this.words.trim();throw e}
    finally{this.close()}}
  quiet(){this.mic?.getTracks().forEach(t=>t.stop());this.mic=this.an=null;this.ctx?.close().catch(()=>{});this.ctx=null;try{navigator.audioSession.type='playback'}catch{}}
  close(){this.state='over';this.quiet();try{this.ws?.close()}catch{}}
}

// This phone's own key stays in the browser's store, where even this page cannot read it out.
const db=()=>new Promise((ok,no)=>{const r=indexedDB.open('snuffle',1);r.onupgradeneeded=()=>r.result.createObjectStore('k');r.onsuccess=()=>ok(r.result);r.onerror=()=>no(r.error)});
const ask=async(mode,f)=>{const d=await db();try{return await new Promise((ok,no)=>{const r=f(d.transaction('k',mode).objectStore('k'));r.onsuccess=()=>ok(r.result);r.onerror=()=>no(r.error)})}finally{d.close()}};

export class Line{
  constructor(call){this.call=call;this.last=0;this.list=[]}
  async open(){
    let k=await ask('readonly',s=>s.get('me'));if(!k){k=await pair();await ask('readwrite',s=>s.put(k,'me'))}
    this.key=k;return this.keys()}
  async keys(){const p=await pub(this.key.publicKey);this.to=await this.call('key',{key:p});return this.to}
  async send(text){const k=await this.keys();if(!k.cloud)throw new Error('The cloud link is not set up yet.');return this.call('ask',{box:await lock({say:text},{...k.phones,cloud:k.cloud})})}
  // new lines, opened; waits up to 25 seconds for one
  async news(quick){
    const a=await this.call('news',{after:this.last,quick}),out=[];
    for(const m of a.msgs){if(m.n<=this.last)continue;this.last=m.n;if(m.box){m.text=await unlock(m.box,this.to.me,this.key.privateKey).catch(()=>null);delete m.box;if(!m.text)continue}out.push(m)}
    this.list=this.list.concat(out).sort((a,b)=>a.n-b.n).slice(-60);return out}
  forget(){this.last=0;this.list=[];this.key=null;ask('readwrite',s=>s.clear()).catch(()=>{})}
}
