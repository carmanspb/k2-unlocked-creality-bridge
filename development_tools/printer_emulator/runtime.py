"""Loopback HTTP backend and continuous metrics for the synthetic printer."""
import asyncio
from email import policy
from email.parser import BytesParser
import ipaddress
import json
import resource
import re
import os
from pathlib import Path
import time
from urllib.parse import urlsplit,parse_qsl,unquote

from .support.errors import BackendError
from .support.json_input import _object, _reject_constant

MAX_BODY=65536


def parse_gcode_upload(content_type, body):
    message = BytesParser(policy=policy.default).parsebytes(
        b'Content-Type: ' + content_type.encode('ascii') + b'\r\n\r\n' + body
    )
    if message.get_content_type() != 'multipart/form-data' or not message.is_multipart() or message.defects:
        raise ValueError('Invalid upload form')
    parts = {}
    for part in message.iter_parts():
        name = part.get_param('name', header='content-disposition')
        if (part.is_multipart() or part.get_content_disposition() != 'form-data'
                or name not in ('root', 'file') or name in parts or part.defects
                or part.get('Content-Transfer-Encoding') is not None):
            raise ValueError('Invalid upload field')
        parts[name] = part
    if set(parts) != {'root', 'file'} or parts['root'].get_payload(decode=True) != b'gcodes':
        raise ValueError('Invalid upload root')
    data = parts['file'].get_payload(decode=True)
    fields = {}
    for match in re.finditer(
        rb'^;[ \t]*(filament used \[mm\]|filament_colour|filament_type)[ \t]*=[ \t]*([^\r\n]*)',
        data, re.MULTILINE,
    ):
        fields[match[1]] = match[2].strip()
    lengths = fields.get(b'filament used [mm]', b'').split(b',', 16)
    colors = fields.get(b'filament_colour', b'').split(b';', 16)
    materials = fields.get(b'filament_type', b'').split(b';', 16)
    tools = []
    if len(lengths) <= 16:
        for tool, length in enumerate(lengths):
            length = length.strip()
            if re.fullmatch(rb'[0-9]{1,12}(?:\.[0-9]{1,8})?', length) is None or float(length) == 0:
                continue
            color = colors[tool].strip(b' "').decode('ascii', 'ignore') if tool < len(colors) else ''
            material = materials[tool].strip(b' "').decode('ascii', 'ignore') if tool < len(materials) else ''
            tools.append({
                'tool': tool,
                'color': color if re.fullmatch(r'#[0-9A-Fa-f]{6}', color) else '',
                'material': material if re.fullmatch(r'[A-Za-z0-9 _+./:-]{1,64}', material) else '',
            })
    return {'filename': parts['file'].get_filename(), 'size': len(data), 'tools': tools, 'data': data}


class EmulatorServer:
    def __init__(self,model,recorder,host='127.0.0.1',port=17125,*,tick=1.,profile_interval=10.,profile_enabled=True):
        if not ipaddress.ip_address(host).is_loopback:raise ValueError('Emulator must bind loopback')
        if type(port) is not int or not 0<=port<=65535:raise ValueError('Invalid emulator port')
        if not .05<=tick<=5 or not 1<=profile_interval<=60:raise ValueError('Invalid sampling interval')
        self.model,self.recorder=model,recorder
        self.host,self.port,self.tick,self.profile_interval=host,port,tick,profile_interval
        self.server=None;self.ticker=None;self.peers=set();self.tasks=set()
        self.profile_enabled=profile_enabled
        self.last_profile=None
        self.requests=self.errors=self.input_bytes=self.output_bytes=0
        self.latency_total=self.latency_max=0.;self.max_tick_lag=0.

    async def start(self):
        self.server=await asyncio.start_server(self._handle,self.host,self.port,limit=16384)
        self.port=self.server.sockets[0].getsockname()[1]
        self.started=time.monotonic();self.cpu=time.process_time();self.last_profile=self.started
        self.last_cpu=self.cpu
        self.recorder.record('events','started',synthetic=True,host=self.host,port=self.port,
                             stages=self.model.stages,cycle_seconds=self.model.cycle_seconds)
        self.ticker=asyncio.create_task(self._tick())
        return self.port

    async def close(self):
        if self.ticker is not None:
            self.ticker.cancel();await asyncio.gather(self.ticker,return_exceptions=True);self.ticker=None
        if self.server is not None:
            self.server.close();await self.server.wait_closed();self.server=None
        for writer in tuple(self.peers):writer.close()
        for task in tuple(self.tasks):task.cancel()
        await asyncio.gather(*tuple(self.tasks),return_exceptions=True)
        self.recorder.record('events','stopped',requests=self.requests,errors=self.errors)

    def profile(self):
        now=time.monotonic();cpu=time.process_time();elapsed=now-self.last_profile
        try:current_rss=int(Path('/proc/self/statm').read_text().split()[1])*os.sysconf('SC_PAGE_SIZE')//1024
        except (OSError,ValueError,IndexError):current_rss=None
        self.recorder.record('profile','sample',scope='emulator process only; excludes bridge and camera',
            stage=self.model.stage,cycle=self.model.cycle,uptime_seconds=now-self.started,
            interval_seconds=elapsed,cpu_seconds=cpu-self.last_cpu,
            one_core_cpu_percent=100*(cpu-self.last_cpu)/max(elapsed,.000001),
            peak_rss_kib=resource.getrusage(resource.RUSAGE_SELF).ru_maxrss,
            current_rss_kib=current_rss,
            requests=self.requests,errors=self.errors,request_bytes=self.input_bytes,response_bytes=self.output_bytes,
            mean_request_ms=1000*self.latency_total/max(1,self.requests),
            max_request_ms=1000*self.latency_max,max_tick_lag_ms=1000*self.max_tick_lag,
            log_bytes=self.recorder.bytes)
        self.last_profile,self.last_cpu=now,cpu

    async def _tick(self):
        due=time.monotonic()
        while True:
            now=time.monotonic();self.max_tick_lag=max(self.max_tick_lag,max(0,now-due))
            if self.model.advance(now-self.started):
                self.recorder.record('events','stage_changed',**self.model.transitions[-1],
                                     command_overrides_reset=True)
            self.recorder.record('events','state',**self.model.summary())
            if self.profile_enabled and now-self.last_profile>=self.profile_interval:self.profile()
            due=now+self.tick
            await asyncio.sleep(self.tick)

    async def dispatch(self,method,path,params):
        if method=='GET' and path=='/emulator/status' and not params:return self.model.summary()
        if method=='GET' and path=='/server/info' and not params:
            return {'result':{'klippy_connected':True,'klippy_state':'ready','synthetic':True}}
        if method=='GET':return await self.model.get(path,params)
        if method=='POST':return await self.model.post(path,params)
        if method=='DELETE':return await self.model.delete(path,params)
        raise BackendError('Unsupported emulator method')

    async def _handle(self,reader,writer):
        task=asyncio.current_task()
        if len(self.peers)>=16:
            writer.close();await writer.wait_closed();return
        self.peers.add(writer);self.tasks.add(task)
        media_response=None
        started=time.perf_counter();status=400;path='[invalid]';method='[invalid]';request_id=None
        try:
            async with asyncio.timeout(5):
                head=await reader.readuntil(b'\r\n\r\n')
                if len(head)>16384:raise ValueError()
                lines=head.decode('ascii').split('\r\n')
                method,target,version=lines[0].split(' ')
                if method not in ('GET','HEAD','POST','DELETE') or version not in ('HTTP/1.0','HTTP/1.1'):
                    raise ValueError()
                url=urlsplit(target)
                if url.scheme or url.netloc or url.fragment or not url.path.startswith('/'):raise ValueError()
                headers={}
                for line in lines[1:-2]:
                    key,sep,value=line.partition(':');key=key.lower()
                    if not sep or key in headers:raise ValueError()
                    headers[key]=value.strip()
                if 'transfer-encoding' in headers:raise ValueError()
                length=headers.get('content-length','0')
                if not length.isascii() or not length.isdecimal() or len(length)>6 or int(length)>MAX_BODY:raise ValueError()
                body=await reader.readexactly(int(length))
                self.input_bytes+=len(head)+len(body)
                path=url.path
                if method=='POST':
                    if url.query or not body:raise ValueError()
                    if path == '/server/files/upload':
                        params = parse_gcode_upload(headers.get('content-type', ''), body)
                    else:
                        params=json.loads(body.decode('utf-8'),object_pairs_hook=_object,parse_constant=_reject_constant)
                else:
                    if body:raise ValueError()
                    pairs=parse_qsl(url.query,keep_blank_values=True,max_num_fields=32)
                    if len(dict(pairs))!=len(pairs):raise ValueError()
                    params=dict(pairs)
                if not isinstance(params,dict):raise ValueError()
                self.requests+=1;request_id=self.requests
                self.recorder.record('traffic','request',side='emulator',request_id=request_id,
                                     method=method,path=path,
                                     params={'size': params['size']} if path == '/server/files/upload' else params)
                asset_key = unquote(path.removeprefix('/server/files/'))
                asset = getattr(self.model, 'media_assets', {}).get(asset_key)
                if asset_key.startswith('gcodes/') and asset_key.lower().endswith(('.gcode', '.gco', '.g')):
                    if asset_key.removeprefix('gcodes/') not in self.model.files:
                        asset = None
                if (method in ('GET', 'HEAD') and not params and path.startswith('/server/files/')
                        and asset_key.startswith(('gcodes/', 'timelapse/'))):
                    if asset is None:
                        status, response = 404, {'error': {'code': 404, 'message': 'Fixture file unavailable'}}
                    else:
                        from .media import asset_http_response, asset_response
                        status, media = asset_response(method, headers, asset)
                        media_response = asset_http_response(method, status, media)
                        response = {'media_bytes': len(media[1])}
                else:
                    response=await self.dispatch(method,path,params)
                    status=200
        except asyncio.CancelledError:raise
        except BackendError:
            status=400;response={'error':{'code':400,'message':'Unsupported or unavailable simulated operation'}}
        except (ValueError,UnicodeError,RecursionError,asyncio.IncompleteReadError,asyncio.LimitOverrunError):
            response={'error':{'code':400,'message':'Invalid emulator request'}}
        except TimeoutError:
            status=408;response={'error':{'code':408,'message':'Emulator request timed out'}}
        except Exception:
            status=500;response={'error':{'code':500,'message':'Emulator operation failed'}}
        finally:
            if not task.cancelling():
                if status!=200:self.errors+=1
                raw=json.dumps(response,separators=(',',':'),allow_nan=False).encode()
                self.recorder.record('traffic','response',side='emulator',request_id=request_id,
                    method=method,path=path,status=status,payload=response,
                    elapsed_ms=1000*(time.perf_counter()-started))
                try:
                    writer.write(media_response if media_response is not None else f'HTTP/1.1 {status} Emulator\r\nContent-Type: application/json\r\nContent-Length: {len(raw)}\r\nConnection: close\r\n\r\n'.encode()+(raw if method != 'HEAD' else b''))
                    await asyncio.wait_for(writer.drain(),2)
                    self.output_bytes+=len(media_response if media_response is not None else raw)
                except (OSError,TimeoutError):pass
            self.latency_total+=time.perf_counter()-started
            self.latency_max=max(self.latency_max,time.perf_counter()-started)
            writer.close()
            try:await asyncio.wait_for(writer.wait_closed(),1)
            except (OSError,TimeoutError):pass
            self.peers.discard(writer);self.tasks.discard(task)
