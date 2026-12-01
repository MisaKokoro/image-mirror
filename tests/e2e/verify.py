from pathlib import Path
import hashlib,json,subprocess,urllib.request,urllib.error,sys
from suite_config import accelerator_url, registry, settings
cfg=settings()
B=Path.cwd();r=B/'results';expected=json.loads((r/'seed.json').read_text());origin=registry(cfg);accelerator=accelerator_url(cfg)
def run(stage,args):
 cmd=[B/'test.sh','docker',*args]
 p=subprocess.run(cmd,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,timeout=150);(r/(stage+'.log')).write_text(p.stdout)
 print(stage,p.returncode,p.stdout[-550:],flush=True)
 if p.returncode:raise RuntimeError(stage)
 return p.stdout
def checkRange():
 busy = expected.get('fixture') == 'turbo-busybox'
 d = expected['layer'] if busy else expected['missing'].split('/')[1]
 repo = 'library/busybox' if busy else 'obd-baseline'
 raw=(B/'registry-data/docker/registry/v2/blobs/sha256'/d[7:9]/d[7:]/'data').read_bytes()
 cases=[]
 boundary = cfg['chunk_size']
 last = len(raw) - 1
 spans = [(0, 0), (0, min(9, last))]
 if boundary <= last:
  spans.extend([(boundary, min(boundary+255, last)), (max(0, boundary-4), min(boundary+5, last))])
 for start,end in spans:
  req=urllib.request.Request(accelerator+'/http://'+origin+'/v2/'+repo+'/blobs/'+d,headers={'Range':f'bytes={start}-{end}'})
  with urllib.request.urlopen(req,timeout=15) as res:
   b=res.read()
   if res.status!=206 or res.headers.get('Content-Range')!=f'bytes {start}-{end}/{len(raw)}' or b!=raw[start:end+1]:
    raise RuntimeError(f'incorrect range response: bytes {start}-{end}')
   cases.append(dict(start=start,end=end,status=res.status,sha256=hashlib.sha256(b).hexdigest()))
 (r/'ranges.json').write_text(json.dumps(cases,indent=2))
def image(name,ref,digest,cmd,expect):
 run('pull-'+name,['pull',ref])
 out=run('inspect-'+name,['image','inspect','--format','{{json .RepoDigests}}',ref])
 if not any(x.endswith('@'+digest) for x in json.loads(out)):raise RuntimeError("unexpected digest: "+out)
 out=run('run-'+name,['run','--rm','--network','none',ref,*cmd])
 if expect not in out:raise RuntimeError("container output mismatch: "+out)
m=sys.argv[1]
if m=='ranges':checkRange()
elif m=='busybox':
 image(m,expected.get('ref',origin+'/library/busybox:1.36.1'),expected['busybox'],['/bin/busybox','sha256sum','/bin/busybox'],json.loads(Path('fixture/image.json').read_text())['expected_output'])
else:
 image(m,origin+'/obd-baseline:'+m,expected['turbo' if m=='warm' else 'cold'],['/bin/sh','-c','cat /opt/obd-test/marker.txt && sha256sum /opt/obd-test/cold.bin'],json.loads((B.parent/'run/fixture/expected.json').read_text())['cold_file_sha256'])
