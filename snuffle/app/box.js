// Locks a message for the phones of one user and their cloud session, so that the server between
// them only passes on what it cannot read. The brain keeps a copy for the session
// (groundwork/snuffle/box.mjs): change both.
// A fresh AES key for each message; it is wrapped for each reader with a fresh ECDH key.
const sub=crypto.subtle,EC={name:'ECDH',namedCurve:'P-256'};
const b64=b=>{let s='';for(const x of new Uint8Array(b))s+=String.fromCharCode(x);return btoa(s)};
const bin=s=>Uint8Array.from(atob(s),c=>c.charCodeAt(0));
export const pair=()=>sub.generateKey(EC,false,['deriveBits']); // the private half cannot be taken out
export const pub=async k=>b64(await sub.exportKey('raw',k));
async function wrap(mine,theirs,id,use){
  const s=await sub.deriveBits({name:'ECDH',public:theirs},mine,256),k=await sub.importKey('raw',s,'HKDF',false,['deriveKey']);
  return sub.deriveKey({name:'HKDF',hash:'SHA-256',salt:new Uint8Array(32),info:new TextEncoder().encode('snuffle 1 '+id)},k,{name:'AES-GCM',length:256},false,[use])}
const ZERO=new Uint8Array(12); // fine here: each wrapping key is used once
// readers: {id: public key}
export async function lock(what,readers){
  const e=await sub.generateKey(EC,false,['deriveBits']),k=crypto.getRandomValues(new Uint8Array(32)),iv=crypto.getRandomValues(new Uint8Array(12)),to={};
  for(const[id,p]of Object.entries(readers))to[id]=b64(await sub.encrypt({name:'AES-GCM',iv:ZERO},await wrap(e.privateKey,await sub.importKey('raw',bin(p),EC,false,[]),id,'encrypt'),k));
  const ck=await sub.importKey('raw',k,'AES-GCM',false,['encrypt']);
  return{e:await pub(e.publicKey),iv:b64(iv),to,ct:b64(await sub.encrypt({name:'AES-GCM',iv},ck,new TextEncoder().encode(JSON.stringify(what))))}}
// null: not meant for this reader (said before it came)
export async function unlock(box,id,mine){
  if(!box?.to?.[id])return null;
  const w=await wrap(mine,await sub.importKey('raw',bin(box.e),EC,false,[]),id,'decrypt');
  const k=await sub.importKey('raw',await sub.decrypt({name:'AES-GCM',iv:ZERO},w,bin(box.to[id])),'AES-GCM',false,['decrypt']);
  return JSON.parse(new TextDecoder().decode(await sub.decrypt({name:'AES-GCM',iv:bin(box.iv)},k,bin(box.ct))))}
