"""Rotating developer traffic logs and reusable transport recording wrappers."""
from datetime import datetime,timezone
import json
import logging
from logging.handlers import RotatingFileHandler
import math
from pathlib import Path
import re
import time

SENSITIVE=re.compile(r'token|jwt|password|secret|authorization|cookie|credential|account|user.?id|serial|machine.?code',re.I)


def sanitize(value,key='',depth=0):
    if SENSITIVE.search(key) or key.lower() in ('key','sn','mac','uuid','did','tb_id','device_name','devicename','deviceid','factorysn','productionsn','devicesn','macaddress'):
        return '[redacted]'
    if depth>12:return '[depth limit]'
    if isinstance(value,dict):
        return {str(k)[:128]:sanitize(v,str(k),depth+1) for k,v in list(value.items())[:128]}
    if isinstance(value,(list,tuple)):return [sanitize(v,'',depth+1) for v in value[:128]]
    if isinstance(value,str):
        if value.startswith(('http://','https://','ws://','wss://')):return '[URL omitted]'
        if re.search(r'eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+',value):return '[token omitted]'
        if key=='script':
            # Never record arbitrary G-code text or shell-like payloads.
            from .support.peripheral_controls import valid_peripheral_script
            valid=(re.fullmatch(r'M(?:104|140|220|221) S[0-9]{1,4}',value) or value=='G28'
                   or re.fullmatch(r'SET_HEATER_TEMPERATURE HEATER=chamber_heater TARGET=[0-9]{1,3}',value)
                   or value in ('_BOX_SET_RUNOUT_SWAP ENABLE=0','_BOX_SET_RUNOUT_SWAP ENABLE=1')
                   or valid_peripheral_script(value))
            if not valid:return '[unsupported script omitted]'
        return value[:2048]
    if type(value) is float and not math.isfinite(value):return '[nonfinite]'
    if value is None or type(value) in (int,float,bool):return value
    return '[unsupported value]'


class Recorder:
    def __init__(self,directory,max_bytes=2*1024*1024,backups=5):
        self.directory=Path(directory);self.directory.mkdir(parents=True,exist_ok=True,mode=0o700)
        self.sequence=0;self.handlers={};self.bytes=0
        for channel in ('traffic','events','profile'):
            handler=RotatingFileHandler(self.directory/(channel+'.jsonl'),maxBytes=max_bytes,
                                       backupCount=backups,encoding='utf-8',delay=True)
            handler.setFormatter(logging.Formatter('%(message)s'));self.handlers[channel]=handler

    def record(self,channel,event,**fields):
        self.sequence+=1
        data=dict(sequence=self.sequence,time_utc=datetime.now(timezone.utc).isoformat(),
                  monotonic_seconds=time.monotonic(),event=event,**sanitize(fields))
        text=json.dumps(data,separators=(',',':'),allow_nan=False)
        self.bytes+=len(text.encode())+1
        self.handlers[channel].handle(logging.LogRecord('emulator',logging.INFO,'',0,text,(),None))

    def close(self):
        for handler in self.handlers.values():handler.close()


class RecordingBackendTransport:
    """Wrap a bridge's backend transport to record its side of the exchange."""
    def __init__(self,inner,recorder):self.inner,self.recorder=inner,recorder

    async def _call(self,method,path,payload):
        started=time.perf_counter()
        self.recorder.record('traffic','backend_request',side='bridge',method=method,path=path,payload=payload)
        try:
            result=await getattr(self.inner,method.lower())(path,payload)
        except Exception as error:
            self.recorder.record('traffic','backend_error',side='bridge',method=method,path=path,
                                 error_type=type(error).__name__)
            raise
        self.recorder.record('traffic','backend_response',side='bridge',method=method,path=path,
                             elapsed_ms=1000*(time.perf_counter()-started),payload=result)
        return result

    async def get(self,path,params):return await self._call('GET',path,params)
    async def post(self,path,payload):return await self._call('POST',path,payload)
    async def delete(self,path,params):return await self._call('DELETE',path,params)


class RecordingCloudTransport:
    """Optional bridge-side recorder; never logs connect credentials or headers."""
    def __init__(self,inner,recorder):self.inner,self.recorder=inner,recorder
    @property
    def protocol_profile(self):return self.inner.protocol_profile
    async def connect(self,credentials):
        await self.inner.connect(credentials)
        self.recorder.record('events','cloud_connected')
    async def close(self):
        try:await self.inner.close()
        finally:self.recorder.record('events','cloud_disconnected')
    def _message(self,event,topic,payload,**fields):
        try:document=json.loads(payload)
        except (ValueError,TypeError,UnicodeError,RecursionError):document={'unparsed_bytes':len(payload)}
        safe_topic=topic if re.fullmatch(r'v1/devices/me/(?:rpc/(?:request|response)/[0-9]+|attributes(?:/response/[0-9]+)?|telemetry)',topic) else '[other topic]'
        self.recorder.record('traffic',event,side='bridge',topic=safe_topic,payload=document,**fields)
    async def receive(self):
        message=await self.inner.receive()
        self._message('cloud_received',message.topic,message.payload,retained=message.retained)
        return message
    async def publish(self,topic,payload):
        self._message('cloud_publish',topic,payload)
        await self.inner.publish(topic,payload)
        self.recorder.record('traffic','cloud_publish_acknowledged',payload_bytes=len(payload))
