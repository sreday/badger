// The Badger logo as a 3D face: its own six shapes, lifted onto the form of a head. Facing forward it is the logo.
import * as T from 'three';
const L=/*LOGO*/null, CX=226.5, CY=248, K=1/200, CAM=8.5, INK='#0f0f10', ORANGE='#ec7030';
const X=px=>(px-CX)*K, Y=py=>(CY-py)*K;
const g2=(x,y,cx,cy,sx,sy)=>Math.exp(-(((x-cx)/sx)**2+((y-cy)/sy)**2));
// how far each spot of the face stands out: a round skull, a long snout, cheeks that fall back
export const depth=(x,y)=>.62*Math.sqrt(Math.max(0,1-(x/1.3)**2-((y-.05)/1.5)**2))+.62*g2(x,y,0,-.74,.44,.5)-.3;
const lift=(x,y,z)=>{const f=(CAM-z)/CAM;return[x*f,y*f,z]}; // keeps the front view exactly the logo
function decal(paths,box,color,off=0,n=64,halo=0){const pad=6+halo,x0=box[0]-pad,y0=box[1]-pad,w=box[2]-box[0]+2*pad,h=box[3]-box[1]+2*pad,s=Math.min(6,1400/Math.max(w,h)),c=document.createElement('canvas');c.width=w*s;c.height=h*s;
  const q=c.getContext('2d');q.scale(s,s);q.translate(-x0,-y0);q.fillStyle='#fff';q.strokeStyle='#fff';q.lineJoin='round';q.lineWidth=halo*2;paths.forEach(d=>{const p=new Path2D(d);q.fill(p);if(halo)q.stroke(p)});
  const t=new T.CanvasTexture(c);t.anisotropy=8;t.generateMipmaps=true;t.minFilter=T.LinearMipmapLinearFilter;
  const g=new T.PlaneGeometry(1,1,n,n),p=g.attributes.position,rest=[];for(let i=0;i<p.count;i++){const px=x0+(p.getX(i)+.5)*w,py=y0+(.5-p.getY(i))*h;rest.push([X(px),Y(py)])}
  const m=new T.Mesh(g,new T.MeshBasicMaterial({color,alphaMap:t,transparent:true,depthTest:false,depthWrite:false,side:T.DoubleSide,toneMapped:false}));
  m.userData.set=(fn)=>{for(let i=0;i<p.count;i++){const[a,b]=rest[i],[x,y]=fn?fn(a,b):[a,b];p.setXYZ(i,...lift(x,y,depth(a,b)+off))}p.needsUpdate=true};m.userData.set();return m}
export function makeHead(){const root=new T.Group(),head=new T.Group();root.add(head);const H=L.head,by=i=>H[i];
  const inkL=decal([by(0).d.split('Z')[0]+'Z'],by(0).box,INK),inkR=decal([by(2).d.split('Z')[0]+'Z'],by(2).box,INK),furL=decal([by(4).d],by(4).box,INK),furR=decal([by(5).d],by(5).box,INK),nose=decal([by(6).d],by(6).box,INK,.12),gap=decal([by(6).d],by(6).box,'#fff',.12,64,9);
  const eyes=[1,3].map(i=>{const b=by(i).box,cx=X((b[0]+b[2])/2),cy=Y((b[1]+b[3])/2),r=(b[2]-b[0])/2*K,m=new T.Mesh(new T.CircleGeometry(1,48),new T.MeshBasicMaterial({color:'#fff',transparent:true,depthTest:false,toneMapped:false}));m.userData={cx,cy,r};return m});
  // the mouth: one more ink shape in the logo's language, there only while it talks
  const N=32,mg=new T.BufferGeometry(),mp=new Float32Array((N+1)*6),ix=[];for(let i=0;i<N;i++){const a=i*2;ix.push(a,a+1,a+2,a+1,a+3,a+2)}mg.setAttribute('position',new T.BufferAttribute(mp,3));mg.setIndex(ix);
  const mouth=new T.Mesh(mg,new T.MeshBasicMaterial({color:INK,side:T.DoubleSide,transparent:true,depthTest:false,toneMapped:false}));mouth.frustumCulled=false;
  const s=453/196,corners=L.corners.map(c=>{const m=decal([c.d],c.box,ORANGE,0,1),p=m.geometry.attributes.position;for(let i=0;i<p.count;i++){const px=c.box[0]-6+((i%2))*(c.box[2]-c.box[0]+12),py=c.box[1]-6+(i>1?1:0)*(c.box[3]-c.box[1]+12);p.setXYZ(i,(px-98)*s*K,(96-py)*s*K+.1,0)}m.userData={sx:c.box[0]<90?-1:1,sy:c.box[1]<90?1:-1};root.add(m);return m});
  [furL,furR,inkL,inkR,...eyes,mouth,gap,nose].forEach((m,i)=>{m.renderOrder=i+1;head.add(m)});
  let blink=2,bl=0,o=0,talk=0,lx=0,ly=0,tilt=0,perk=0,big=0,th=0;
  root.userData.mouth=()=>o;
  root.userData.tick=(t,dt,st)=>{const e=r=>1-Math.exp(-dt*r),on=(a,b)=>st.mode===a?b:0;o+=((st.mouth||0)-o)*e(26);talk+=(on('speak',1)-talk)*e(10);
    const gx=st.mode==='think'?.55:st.x||0,gy=st.mode==='think'?.75:st.y||0;lx+=(gx-lx)*e(7);ly+=(gy-ly)*e(7);tilt+=(on('listen',.13)-tilt)*e(7);perk+=(on('listen',1)-perk)*e(11);big+=(on('listen',1)-big)*e(9);th+=(on('think',1)-th)*e(6);
    const calm=st.still?0:1;head.rotation.set(-ly*.24-o*.05,lx*.36+Math.sin(t*.6)*.025*calm,tilt+Math.sin(t*.8)*.008*calm);head.position.y=Math.sin(t*1.5)*.012*calm+talk*.07+o*.03;
    const ear=side=>(x,y)=>{const w=Math.min(1,Math.max(0,(y-.42)/.5)),a=side*(perk*.1+Math.sin(t*1.3+side)*.012*calm)*w,dx=x-side*.5,dy=y-.42;return[side*.5+dx*Math.cos(a)+dy*Math.sin(a),.42-dx*Math.sin(a)+dy*Math.cos(a)*(1+.05*perk*w)]};inkL.userData.set(ear(-1));inkR.userData.set(ear(1));
    const cheek=side=>(x,y)=>{const w=Math.min(1,Math.max(0,(.05-y)/.75));return[x+side*o*.07*w,y-o*.11*w]};furL.userData.set(cheek(-1));furR.userData.set(cheek(1));
    blink-=dt;if(blink<0){bl=.17;blink=2.4+Math.random()*3.6}bl=Math.max(0,bl-dt);const shut=bl>0?Math.sin((1-bl/.17)*Math.PI):0;
    eyes.forEach(m=>{const u=m.userData,x=u.cx+lx*.014,y=u.cy+ly*.014,r=u.r*(1+.16*big);m.position.set(...lift(x,y,depth(x,y)+.01));m.scale.set(r*(1+.12*shut),r*(1-.88*shut),1)});
    const w=.25-o*.03,y0=Y(442)-.085;for(let i=0;i<=N;i++){const k=i/N*2-1,x=k*w,c=Math.pow(1-k*k,.55),top=y0+.045*k*k,bot=top-c*(.028+o*.185),z=depth(x,y0)+.05;mp.set(lift(x,top,z),i*6);mp.set(lift(x,bot,z),i*6+3)}mg.attributes.position.needsUpdate=true;mouth.material.opacity=Math.min(1,talk*1.6);mouth.visible=talk>.03;
    corners.forEach((m,i)=>{const q=Math.max(0,Math.sin(t*4-[0,1,2,3][i]*Math.PI/2)),k=.09*perk+.08*th*q+talk*.05;m.position.set(m.userData.sx*k,m.userData.sy*k-(m.userData.sy<0?talk*.07:0),0)});};
  return root}
export {T};
