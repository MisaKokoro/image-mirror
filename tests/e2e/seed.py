"""Write the image-mirror layout to this suite's private Mooncake instance."""
import argparse
import ctypes as c,hashlib,json
from pathlib import Path

def require(ok, message):
 if not ok:raise RuntimeError(str(message))

from suite_config import MAX_CHUNK_SIZE, add_chunksize, connection, registry, settings
cfg=settings(); master,metadata=connection(cfg)
B=Path.cwd(); base=B.parent; sdk=c.CDLL('libmooncake_store.so')
ptr=c.c_void_p; u=c.c_uint64;s=c.c_char_p;i=c.c_int
def api(name,result,*args):
 fn=getattr(sdk,'mooncake_store_'+name);fn.argtypes=args;fn.restype=result;return fn
create=api('create',ptr);setup=api('setup',i,ptr,s,s,u,u,s,s,s)
destroy=api('destroy',None,ptr)
register=api('register_buffer',i,ptr,ptr,c.c_size_t);unregister=api('unregister_buffer',i,ptr,ptr)
put=api('put_from',i,ptr,s,ptr,c.c_size_t,ptr);size=api('get_size',c.c_int64,ptr,s)
get=api('get_into',c.c_int64,ptr,s,ptr,c.c_size_t)
parser = argparse.ArgumentParser(description=__doc__)
add_chunksize(parser)
block = parser.parse_args().chunk_size or cfg['chunk_size']
require(type(block) is int and 1 <= block <= MAX_CHUNK_SIZE, 'invalid configured chunk size')
keys=[]; namespace='image-mirror/v1/'
cache=Path('registry-data/docker/registry/v2');turbo=base/'run/registry-data/docker/registry/v2'
def data(root,d):
 value=(root/'blobs/sha256'/d[7:9]/d[7:]/'data').read_bytes()
 require(d=='sha256:'+hashlib.sha256(value).hexdigest(), 'fixture digest mismatch: '+d)
 return value
def write(k,b):
 key=(namespace+k).encode();require(0<len(b)<=len(buf), "invalid object size: "+k)
 c.memmove(buf,b,len(b))
 rc=put(h,key,buf,len(b),None)
 if rc==-705:
  require(size(h,key)==len(b) and get(h,key,buf,len(b))==len(b) and buf[:len(b)]==b, "key conflict: "+k)
 elif rc!=0:raise RuntimeError((k,rc))
 keys.append(k)
def blob_chunk_size(digest, length):
    # Reserve the layout before writing numbered chunks. Concurrent preheaters
    # must use the same boundaries even when their configured defaults differ.
    key = f'blob/{digest}/info'
    encoded = (namespace + key).encode()
    info = json.dumps(dict(size=length, chunkSize=block)).encode()
    n = size(h, encoded)
    if n == -704:
        c.memmove(buf, info, len(info))
        rc = put(h, encoded, buf, len(info), None)
        require(rc in (0, -705), (key, rc))
        n = size(h, encoded)
    require(0 < n <= len(buf), f'invalid metadata size for {digest}: {n}')
    require(get(h, encoded, buf, n) == n, f'cannot read layout for {digest}')
    stored = json.loads(buf[:n])
    chunk = stored['chunkSize']
    require(stored['size'] == length and type(chunk) is int and 1 <= chunk <= MAX_CHUNK_SIZE,
            f'invalid stored layout for {digest}')
    keys.append(key)
    return chunk

def blob(root,d,origin=None,omit=None):
    b = data(root, d)
    chunk = blob_chunk_size(d, len(b))
    if origin:
        write(f'origin/{origin}/{d}', b'http')
    for start in range(0, len(b), chunk):
        index = start // chunk
        if index != omit:
            write(f'blob/{d}/chunks/{index}', b[start:start+chunk])
    return chunk
def manifest(root,repo,tag,aliases):
 d=(root/f'repositories/{repo}/_manifests/tags/{tag}/current/link').read_text();raw=data(root,d);m=json.loads(raw)
 for item in [m['config'],*m['layers']]:blob(root,item['digest'])
 write('manifest/'+d,raw)
 for alias in aliases:write('ref/'+alias,d.encode())
 return d
h=create();require(h, "Mooncake client creation failed")
try:
 require(setup(h,cfg['local_ip'].encode(),metadata.encode(),0,32<<20,b'tcp',b'',master.encode())==0, "Mooncake setup failed")
 buf=c.create_string_buffer(MAX_CHUNK_SIZE);require(register(h,buf,len(buf))==0, "Mooncake buffer registration failed")
 try:
  orig=registry(cfg)
  repo='obd-baseline'
  d=(cache/f'repositories/{repo}/_manifests/tags/warm/current/link').read_text()
  layers=json.loads(data(cache,d))['layers']
  # Leave chunk zero of the original base layer out to exercise the range fallback.
  for n,layer in enumerate(layers):
   chunk = blob(cache,layer['digest'],orig+'/'+repo,0 if n==0 else None)
   if n == 0: missing_chunk_size = chunk
  busy=manifest(cache,'library/busybox','1.36.1',[orig+'/library/busybox:1.36.1','docker.io/library/busybox:1.36.1'])
  warm=manifest(turbo,repo,'turbo-gzip',[orig+'/'+repo+':warm'])
  absent='blob/'+layers[0]['digest']+'/chunks/0'
  require(size(h,(namespace+absent).encode()) == -704, 'expected an absent chunk: '+absent)
  Path('results/seed.json').write_text(json.dumps(dict(objects=len(set(keys)),busybox=busy,turbo=warm,cold=d,missing=absent,missingChunkSize=missing_chunk_size),indent=2))
 finally:unregister(h,buf)
finally:destroy(h)
