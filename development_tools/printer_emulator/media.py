"""Read-only synthetic media fixtures; separate from the loopback control API."""
import asyncio
import base64
import ipaddress
import re
import struct
import subprocess
import zlib
import hashlib
from urllib.parse import urlsplit,urlunsplit,unquote


def preview_png(color=(230,90,45)):
    def chunk(kind,data):return struct.pack('!I',len(data))+kind+data+struct.pack('!I',zlib.crc32(kind+data)&0xffffffff)
    width=height=128;rows=[]
    for y in range(height):
        row=bytearray()
        for x in range(width):
            inside=24<x<104 and 26<y<106
            value=color if inside else (36,40,48)
            if inside and (x<29 or y<31 or x>99 or y>101):value=(245,245,245)
            row.extend(value)
        rows.append(b'\0'+row)
    return b'\x89PNG\r\n\x1a\n'+chunk(b'IHDR',struct.pack('!IIBBBBB',width,height,8,2,0,0,0))+chunk(b'IDAT',zlib.compress(b''.join(rows)))+chunk(b'IEND',b'')


def prepare_assets(directory):
    directory.mkdir(parents=True,exist_ok=True,mode=0o700)
    assets={}
    for name,color in (('fixture_cube',(230,90,45)),('fixture_multicolor',(60,180,95)),('fixture_benchy',(65,130,225))):
        png=preview_png(color);assets[name+'.png']=('image/png',png)
        assets['gcodes/.thumbs/'+name+'-128x128.png']=('image/png',png)
        assets['downloads/humbnail/.thumbs/'+name+'-128x128.png']=('image/png',png)
        assets['downloads/thumbnail/.thumbs/'+name+'-128x128.png']=('image/png',png)
        # Embedded slicer thumbnail is the same source used by metadata readers.
        encoded=base64.b64encode(png).decode()
        text='; thumbnail begin 128x128 '+str(len(encoded))+'\n'+''.join('; '+encoded[i:i+78]+'\n' for i in range(0,len(encoded),78))+'; thumbnail end\nG28\n'
        (directory/(name+'.gcode')).write_text(text)
    clip=directory/'fixture_timelapse.mp4'
    if not clip.exists():
        subprocess.run(['ffmpeg','-nostdin','-hide_banner','-loglevel','error','-f','lavfi',
            '-i','testsrc2=size=320x240:rate=5','-t','3','-c:v','libx264','-threads','1',
            '-pix_fmt','yuv420p','-movflags','+faststart','-y',str(clip)],
            stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,check=True,timeout=20)
    assets['fixture_timelapse.mp4']=('video/mp4',clip.read_bytes())
    assets['timelapse/fixture_timelapse.mp4'] = assets['fixture_timelapse.mp4']
    assets['downloads/video/fixture_timelapse.mp4'] = assets['fixture_timelapse.mp4']
    return assets


class FixtureMediaServer:
    def __init__(self,url,assets,recorder):
        parsed=urlsplit(url)
        address=ipaddress.ip_address(parsed.hostname)
        if parsed.scheme!='http' or parsed.path not in ('','/') or parsed.query or parsed.fragment or parsed.username or parsed.password or parsed.port is None or (parsed.port == 0 and not address.is_loopback) or address.is_multicast:
            raise ValueError('Expected explicit PC media listener URL')
        self.host=str(address);self.port=parsed.port;self.url=url.rstrip('/')
        self.assets=assets;self.recorder=recorder;self.server=None;self.tasks=set()
    async def start(self):
        self.server=await asyncio.start_server(self.handle,self.host,self.port,limit=16384)
        self.port = self.server.sockets[0].getsockname()[1]
        host = f'[{self.host}]' if ':' in self.host else self.host
        self.url = urlunsplit(('http', f'{host}:{self.port}', '', '', ''))
    async def close(self):
        if self.server:self.server.close();await self.server.wait_closed()
        for task in tuple(self.tasks):task.cancel()
        await asyncio.gather(*self.tasks,return_exceptions=True)
    async def handle(self,reader,writer):
        task=asyncio.current_task()
        if len(self.tasks)>=16:writer.close();return
        self.tasks.add(task)
        peer=writer.get_extra_info('peername')
        local=bool(peer and (peer[0]==self.host or ipaddress.ip_address(peer[0]).is_loopback))
        self.recorder.record('traffic','fixture_media_connection',local_client=local)
        try:
            async with asyncio.timeout(5):
                raw=await reader.readuntil(b'\r\n\r\n')
                if len(raw)>16384:raise ValueError()
                lines=raw.decode('ascii').split('\r\n');method,target,version=lines[0].split(' ')
                key=unquote(target.removeprefix('/'),errors='strict')
                if method not in ('GET','HEAD') or not target.startswith('/') or key not in self.assets:
                    # Record failed fetches too, without exposing arbitrary URLs,
                    # query tokens, phone addresses or filenames outside the fixtures.
                    route=next((p for p in ('downloads/thumbnail/','downloads/humbnail/','gcodes/')
                                if key.startswith(p)),'other')
                    self.recorder.record('traffic','fixture_media_not_found',local_client=local,
                        route=route,target_hash=hashlib.sha256(target.encode()).hexdigest(),
                        encoded='%' in target,embedded_url='://' in key,
                        fixture=next((name for name in ('fixture_cube','fixture_benchy','fixture_multicolor')
                                      if name in key),None))
                    writer.write(b'HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n');await writer.drain();return
                headers={}
                for line in lines[1:]:
                    if not line:continue
                    name,sep,value=line.partition(':')
                    if not sep or name.lower() in headers:raise ValueError()
                    headers[name.lower()]=value.strip()
                mime,data=self.assets[key];size=len(data);start=0;end=size-1;status='200 OK';extra=''
                if 'range' in headers and method == 'GET':
                    match = re.fullmatch(r'bytes=([0-9]{0,19})-([0-9]{0,19})', headers['range'])
                    if match and match[1]:
                        start = int(match[1])
                        end = min(int(match[2]), size - 1) if match[2] else size - 1
                    elif match and match[2]:
                        start = max(0, size - int(match[2]))
                    else:
                        start = size
                    if not 0 <= start <= end < size:
                        writer.write((f'HTTP/1.1 416 Range Not Satisfiable\r\nContent-Range: bytes */{size}\r\n'
                                      'Content-Length: 0\r\nConnection: close\r\n\r\n').encode())
                        await writer.drain()
                        return
                    status = '206 Partial Content'
                    extra = f'Content-Range: bytes {start}-{end}/{size}\r\n'
                body=data[start:end+1]
                writer.write((f'HTTP/1.1 {status}\r\nContent-Type: {mime}\r\nContent-Length: {len(body)}\r\nAccept-Ranges: bytes\r\nAccess-Control-Allow-Origin: *\r\n{extra}Connection: close\r\n\r\n').encode())
                if method=='GET':writer.write(body)
                await writer.drain()
                self.recorder.record('traffic','fixture_media',asset=key,bytes=len(body),partial=status.startswith('206'))
        except (OSError,ValueError,TimeoutError,UnicodeError,asyncio.IncompleteReadError,asyncio.LimitOverrunError) as error:
            self.recorder.record('traffic','fixture_media_error',local_client=local,error_type=type(error).__name__)
        finally:writer.close();self.tasks.discard(task)
