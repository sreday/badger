import base64,pathlib,os
b=lambda f:base64.b64encode(pathlib.Path(f).read_bytes()).decode()
pathlib.Path('head.built.js').write_text(pathlib.Path('head.js').read_text().replace('/*LOGO*/null',pathlib.Path('logo.json').read_text()))
h=pathlib.Path('page.html').read_text()
for k,v in {'@@THREE@@':'data:text/javascript;base64,'+b('three.module.min.js'),'@@HEAD@@':'data:text/javascript;base64,'+b('head.built.js'),'@@F@@':b('sydney.mp3'),'@@M@@':b('warm.mp3')}.items():h=h.replace(k,v)
d=pathlib.Path(os.path.expanduser('~/Desktop/snuffle heads'));d.mkdir(exist_ok=True);[f.unlink() for f in d.glob('snuffle heads.html')]
(d/'snuffle.html').write_text(h)
