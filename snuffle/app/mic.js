// The microphone as 16 kHz pieces of 0.1 second, whatever rate the phone records in.
registerProcessor('mic',class extends AudioWorkletProcessor{
  constructor(){super();this.step=sampleRate/16000;this.sum=0;this.n=0;this.at=0;this.out=new Int16Array(1600);this.k=0;this.port.onmessage=()=>{this.send();this.port.postMessage(null)}}
  send(){if(this.k)this.port.postMessage(this.out.slice(0,this.k));this.k=0}
  process([[c]]){if(c)for(const v of c){this.sum+=v;this.n++;this.at++;
      while(this.at>=this.step){this.at-=this.step;this.last=this.n?this.sum/this.n:this.last;this.sum=this.n=0;this.out[this.k++]=Math.max(-1,Math.min(1,this.last||0))*32767;if(this.k===1600)this.send()}}
    return true}
});
