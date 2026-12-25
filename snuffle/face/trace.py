# the logo's shapes as vector paths, in logo pixels (453 x 442, y down)
import subprocess,re,json
from PIL import Image
import numpy as np
B='/Users/marek/Documents/GitHub/badger/snout/assets/'
def trace(im,k):
    a=im.getchannel('A').resize((im.width*k,im.height*k),Image.LANCZOS)
    Image.fromarray(np.where(np.array(a)>127,0,255).astype('uint8')).convert('1').save('t.pbm')
    subprocess.run(['potrace','t.pbm','-s','-o','t.svg','-t','400','-O','0.6','-a','1.1','-u','10'],check=True)
    s=open('t.svg').read();g=re.search(r'translate\(([-\d.]+),([-\d.]+)\) scale\(([-\d.]+),([-\d.]+)\)',s);tx,ty,sx,sy=map(float,g.groups())
    out=[]
    for d in re.findall(r' d="([^"]+)"',s):
        cur=[0,0]
        for sub in re.findall(r'[mM][^mM]+',d):
            tok=re.findall(r'[a-zA-Z]|-?[\d.]+',sub);i=0;cmd=None;P=[];path=[]
            def pt(rel):
                nonlocal i
                x,y=float(tok[i]),float(tok[i+1]);i+=2
                return [x+(cur[0] if rel else 0),y+(cur[1] if rel else 0)]
            T=lambda p:[round((p[0]*sx+tx)/k,2),round((p[1]*sy+ty)/k,2)]
            while i<len(tok):
                if tok[i].isalpha():
                    cmd=tok[i];i+=1
                    if cmd in 'zZ':path.append('Z');continue
                rel=cmd.islower()
                if cmd in 'mM':
                    cur=pt(rel);start=cur;p=T(cur);P.append(p);path.append(f'M{p[0]} {p[1]}');cmd='l' if rel else 'L'
                elif cmd in 'lL':cur=pt(rel);p=T(cur);P.append(p);path.append(f'L{p[0]} {p[1]}')
                elif cmd in 'cC':
                    q=[pt(rel) for _ in range(3)];cur=q[2];q=[T(x) for x in q];P.append(q[2]);path.append('C'+' '.join(f'{x[0]} {x[1]}' for x in q))
            cur=start;A=np.array(P);out.append(dict(d=''.join(path),box=[*A.min(0).tolist(),*A.max(0).tolist()]))
    return out
head=trace(Image.open(B+'head/hub-head.png').convert('RGBA'),8)
corners=trace(Image.open(B+'head/corners.png').convert('RGBA'),16)
for n,o in(('head',head),('corners',corners)):
    print(n);[print('  ',[round(v) for v in p['box']],len(p['d'])) for p in o]
json.dump(dict(head=head,corners=corners),open('logo.json','w'))
