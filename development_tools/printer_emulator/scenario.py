"""Deterministic scenario engine. No devices, files, sockets or cloud access."""
import math
import re
from copy import deepcopy
from pathlib import PurePosixPath

from .support.errors import BackendError
from .support.pc_simulator import PCSimulatorTransport
from .support.status_query import valid_status_query

STAGES=(('idle',60),('heating',30),('printing',90),('paused',20),
        ('printing_final',30),('complete',20),('cooling',30))
FAST_PRINT_STAGES = (('idle', 3), ('heating', 2), ('printing', 115), ('complete', 3))
MATERIALS=(('PLA','FF0000','Fixture PLA'),('PETG','00FF00','Fixture PETG'),
           ('ABS','0000FF','Fixture ABS'),('PLA','FF0000','Refill PLA'))


STOCK_FANS = ('output_pin fan0', 'output_pin fan1', 'output_pin fan2')
NATIVE_FANS = ('fan', 'temperature_fan chamber_exhaust_fans', 'fan_generic auxiliary_fan')
STOCK_LED, NATIVE_LED = 'output_pin LED', 'output_pin chamber_led'


class PrinterScenario(PCSimulatorTransport):
    def __init__(self, *, stage_seconds=None, cfs_schema='native-v1', printer_settings=None, commands_profile='stock-k2', workload='normal'):
        if stage_seconds is not None and (type(stage_seconds) is not int or not 1<=stage_seconds<=120):
            raise ValueError('Stage duration must be 1..120 seconds')
        if commands_profile not in ('stock-k2', 'native-k2'):
            raise ValueError('Expected a stock-k2 or native-k2 commands profile')
        super().__init__(cfs_schema=cfs_schema,peripheral_profile=commands_profile,
                         speed_max_percent=300,flow_max_percent=200,
                         enable_cfs_settings=cfs_schema=='native-v1',enable_homing=True)
        if commands_profile == 'stock-k2':
            self.fan_objects, self.fan_field, self.led_object = STOCK_FANS, 'value', STOCK_LED
            self.inactive_peripherals = {*NATIVE_FANS, NATIVE_LED}
        else:
            self.fan_objects, self.fan_field, self.led_object = NATIVE_FANS, 'speed', NATIVE_LED
            self.inactive_peripherals = {*STOCK_FANS, STOCK_LED, 'gcode_macro PRINTER_PARAM'}
        for name in self.inactive_peripherals:
            del self._status[name]
        # The stock settings UI hides its Auto action when this policy is off.
        # Enable it in the demonstration fixture; real adapters report backend state.
        self._status['box']['runout_swap_enabled' if cfs_schema=='native-v1' else 'auto_refill']=(
            True if cfs_schema=='native-v1' else 1)
        self.printer_settings=deepcopy(printer_settings if printer_settings is not None else {
            'extruder':{'max_temp':350},'heater_bed':{'max_temp':120},
            'heater_generic chamber_heater':{'max_temp':65},
            **{'stepper_'+axis:{'position_min':0,'position_max':maximum} for axis,maximum in (('x',350),('y',350),('z',350))}})
        for heater in ('extruder','heater_bed','heater_generic chamber_heater'):
            maximum=self.printer_settings[heater]['max_temp']
            if type(maximum) not in (int,float) or not math.isfinite(maximum) or not 0<maximum<=1000:
                raise ValueError('Invalid fixture heater limit')
        self.schema=cfs_schema
        if workload not in ('normal', 'fast-print'):
            raise ValueError('Expected a normal or fast-print workload')
        self.workload = workload
        stages = FAST_PRINT_STAGES if workload == 'fast-print' else STAGES
        self.stages = tuple((name, stage_seconds or duration) for name, duration in stages)
        self.cycle_seconds=sum(duration for _,duration in self.stages)
        self.stage=None;self.cycle=0;self.elapsed=0.;self.manual_job=None
        self.timeline=0.;self.manual_until=0.;self.manual_print_active=False
        self.loaded_override=''
        self.progress=0.;self.transitions=[]
        self.peripheral_overrides=set();self.motion_overrides=set()
        self.files={name:dict(path=name,size=size,modified=1700000000+index,permissions='rw')
                    for index,(name,size) in enumerate((('fixture_cube.gcode',12000),
                        ('fixture_multicolor.gcode',24000),('fixture_benchy.gcode',36000)))}
        self.history_jobs = {uid: dict(job_id=uid, filename=name, status='completed',
                                       start_time=1700000000, end_time=1700000120)
                             for uid, name in [('000002', 'fixture_cube.gcode'),
                                               ('000001', 'fixture_benchy.gcode')]}
        self.file_tools = {
            name: [
                {'tool': tool, 'color': '#' + MATERIALS[tool][1], 'material': MATERIALS[tool][0], 'used_mm': 1200.0 if tool == 0 else 600.0}
                for tool in range(2 if name == 'fixture_multicolor.gcode' else 1)
            ] for name in self.files
        }
        if cfs_schema == 'native-v1':
            self._status['box'].update(print_mapping_version=1, print_info=None)
        self.preview_names={name:name.removesuffix('.gcode')+'.png' for name in self.files}
        self.thumbnail_exports={}
        self.rfid_deadlines={}
        self.app_status={}
        if cfs_schema == 'native-v1':
            self._status['box']['cloud_cfs_settings'] = dict(cAutoFeed=0, cSelfTest=0, cAutoUpdateFilament=0)
            self._status['box'].update(rfid_insert_reading_enabled=False, rfid_startup_reading_enabled=False)
        self.filament_operation=None
        self.last_filament_operation=None
        self.options={}
        self.material_edits={}
        self.timelapse_removed=False
        self.timelapse_uploaded=None
        self.material_details={}
        self.cfs_request = 1
        self.cfs_results = {}
        self.cfs_profile_revisions = {}
        self.external_spool=dict(c_id='R1A',present=True,material='PLA',color='FFAA00',
                                 name='Fixture external PLA',percent=100,selected=False)
        self.advance(0)

    def advance(self, elapsed):
        if type(elapsed) not in (int,float) or not math.isfinite(elapsed) or elapsed<self.elapsed:
            raise ValueError('Expected monotonic scenario time')
        dt=elapsed-self.elapsed
        hold_until = self.manual_until
        if self.manual_print_active:
            if self.manual_job == 'paused':
                self.manual_print_ends += dt
            hold_until = max(hold_until, self.manual_print_ends)
        self.timeline+=max(0,elapsed-max(self.elapsed,hold_until))
        self.elapsed=float(elapsed)
        cycle=int(self.timeline//self.cycle_seconds)
        local=self.timeline%self.cycle_seconds
        for name,duration in self.stages:
            if local<duration:break
            local-=duration
        changed=(name,cycle)!=(self.stage,self.cycle)
        if changed:
            old=self.stage;self.stage=name;self.cycle=cycle;self.manual_job=None;self.manual_print_active=False
            self.peripheral_overrides.clear();self.motion_overrides.clear()
            if name=='idle':self.progress=0.
            if name=='complete':self.progress=1.
            hot=name in ('heating','printing','paused','printing_final')
            for heater,target in (('extruder',210),('heater_bed',60),('heater_generic chamber_heater',40)):
                self._status[heater]['target']=float(min(target,self.printer_settings[heater]['max_temp']) if hot else 0)
            self.transitions.append(dict(previous=old,stage=name,cycle=cycle,
                                         elapsed_seconds=round(elapsed,3)))
            self.transitions=self.transitions[-16:]
        if self.manual_print_active and self.elapsed>=self.manual_print_ends:
            self.manual_print_active=False;self.manual_job='complete';self.progress=1.
        if self.filament_operation and self.elapsed>=self.filament_operation['deadline']:
            operation=self.filament_operation;self.filament_operation=None
            self.last_filament_operation=operation
            if 'request_id' in operation:
                self.cfs_results[operation['request_id']]['state'] = 'succeeded'
            self.app_status.update(feedState=0,feedStateProgress=100)
            selected=operation['cId'] if operation['feed']==1 else ''
            self.loaded_override=selected
        job=self._status['print_stats']
        states={'idle':'standby','heating':'standby','printing':'printing','paused':'paused',
                'printing_final':'printing','complete':'complete','cooling':'complete'}
        state=self.manual_job or states[name]
        # A skipped stage does not manufacture time spent printing.
        step=min(dt,5)
        if state=='printing':
            self.progress=min(.999,self.progress+step/120)
            job['print_duration']+=step
            x_period, y_period = (.35, .43) if self.workload == 'fast-print' else (5, 7)
            self._status['gcode_move']['gcode_position']=[round(110+80*math.sin(elapsed/x_period),2),
                round(110+80*math.cos(elapsed/y_period),2),round(20*self.progress,2),
                round(1000*self.progress,2)]
        for axis in 'XYZ':
            limits=self.printer_settings.get('stepper_'+axis.lower())
            if limits:
                index='XYZ'.index(axis);position=self._status['gcode_move']['gcode_position']
                position[index]=max(limits.get('position_min',0),min(limits['position_max'],position[index]))
        if name=='idle' and state=='standby':job['print_duration']=0.
        job.update(state=state,filename='' if name=='idle' and self.manual_job is None else
                   job.get('filename') or 'fixture_multicolor.gcode',
                   info={'current_layer':int(self.progress*100) if self.progress else None,
                         'total_layer':100 if state!='standby' else None})
        self._status['virtual_sdcard']['progress']=self.progress
        for index,key in enumerate(('modelFanPct','caseFanPct','auxiliaryFanPct')):
            if key not in self.peripheral_overrides:
                percent=int(40+index*10+10*math.sin(elapsed/(6+index))) if state=='printing' else 0
                duty=int(percent/100*255)
                ratio = duty / 255 if index == 0 else percent / 100
                if self.peripheral_profile == 'stock-k2':
                    minimum = self._status['gcode_macro PRINTER_PARAM'][f'fan{index}_min']
                    ratio = (minimum + (255-minimum)*duty/255)/255 if duty else 0.
                self._status[self.fan_objects[index]][self.fan_field] = ratio
        if 'led' not in self.peripheral_overrides:
            self._status[self.led_object]['value']=float(name!='idle' or int(local//15)%2==0)
        for field,base,amplitude in (('speed_factor',1.,.1),('extrude_factor',1.,.02)):
            if field not in self.motion_overrides:
                self._status['gcode_move'][field]=round(base+amplitude*math.sin(elapsed/9),3) if state=='printing' else 1.
        for index,heater in enumerate(('extruder','heater_bed','heater_generic chamber_heater')):
            reading=self._status[heater]
            target=reading['target'] or 25+index+1.5*math.sin(elapsed/11)
            delta=target-reading['temperature']
            heating_rate=(8,2,1)[index]
            reading['temperature']=round(reading['temperature']+max(-step*3,min(step*heating_rate,delta)),2)
        self.humidity=round(45+8*math.sin(elapsed/23),1)
        self.cfs_temperature=round(29+3*math.sin(elapsed/31),1)
        self.spools=[]
        selected = ord(self.loaded_override[-1]) - ord('A') if self.loaded_override.startswith('T1') else -1
        external_selected = self.loaded_override in ('R1A', 'T0A')
        self.external_spool['selected'] = external_selected
        for index,(material,color,label) in enumerate(MATERIALS):
            material,color,label=self.material_edits.get(index,(material,color,label))
            present=index==selected or not(name=='idle' and int(local//15)%4==2 and index==2)
            self.spools.append(dict(index=index,present=present,material=material,color=color,name=label,
                percent=max(0,100-index*20-int(self.progress*15)),selected=index==selected))
        if self.schema=='native-v1':
            box=self._status['box'];box['loaded_slot']=4 if external_selected else selected
            box['filament_detected'] = external_selected or selected >= 0
            operation = self.filament_operation or self.last_filament_operation
            active = self.filament_operation is not None
            box['operation'] = ({
                'kind': 'load' if operation['feed'] else 'unload',
                'state': 'running' if active else 'succeeded',
                'progress': 0 if active else 100,
                'temperature': operation['temperature'],
            } if operation else None)
            box['boxes'][0].update(temp_c=self.cfs_temperature, humidity_pct=self.humidity,
                cloud_compatibility=dict(type='MF003', sn='', drierState=0, ac=0, materialBinStatus=[
                    dict(addr=1, num=0, targetTemp=0, temperature=int(self.cfs_temperature),
                         dryAndHumidity=int(self.humidity), totalTime=0, leftTime=0, mode=0,
                         autoDryEnable=0, autoHumidityEnable=0, progress=0, humidityFanOn=0)]))
            for spool,slot in zip(self.spools,box['slots']):
                slot.update(present=spool['present'],loaded=spool['selected'],material=spool['material'],
                    color=spool['color'],brand=self.material_details.get('T1'+'ABCD'[slot['index']], {}).get('brand', 'PC fixture'),name=spool['name'],rfid_percent=spool['percent'],
                    rfid_refresh_active=self.rfid_deadlines.get('T1'+'ABCD'[slot['index']], 0) > self.elapsed,
                    cloud_compatibility=dict(rfid='', rfidState=1 if spool['present'] else 2,
                                             editStatus=int(spool['present']), state=0, scrap=0))
            box['slots'][4].update(material=self.external_spool['material'],color=self.external_spool['color'],
                                   name=self.external_spool['name'],brand=self.material_details.get('R1A', {}).get('brand', 'PC fixture'),loaded=external_selected,
                                   cloud_compatibility=dict(rfid='', rfidState=1, editStatus=1, state=0,
                                       attach=self.external_spool['present'], progress=self.external_spool['percent']/100))
        else:
            box=self._status['box'];unit=box['T1']
            unit.update(temperature=str(self.cfs_temperature),dry_and_humidity=str(int(self.humidity)),
                vender=['PC fixture']*4,material_type=[s['material'] for s in self.spools],
                color_value=[s['color'] for s in self.spools])
        return changed

    def summary(self):
        return dict(synthetic=True,stage=self.stage,cycle=self.cycle,elapsed_seconds=round(self.elapsed,3),
                    cycle_seconds=self.cycle_seconds,job=deepcopy(self._status['print_stats']),
                    progress=self.progress,spools=deepcopy(self.spools),
                    heaters={name:deepcopy(self._status[name]) for name in
                        ('extruder','heater_bed','heater_generic chamber_heater')},
                    motion=deepcopy(self._status['gcode_move']),
                    fans={f'fan{index}':self._status[name][self.fan_field] for index, name in enumerate(self.fan_objects)},
                    led=self._status[self.led_object]['value'],
                    auto_refill=int(self._status['box'].get('runout_swap_enabled',self._status['box'].get('auto_refill',0))),
                    material_details=deepcopy(self.material_details),
                    external_spool=deepcopy(self.external_spool),
                    cfs_temperature=self.cfs_temperature,humidity=self.humidity,
                    rfid_states={slot:1 for slot,deadline in self.rfid_deadlines.items() if deadline>self.elapsed},
                    app_status=deepcopy(self.app_status),
                    media_base_url=getattr(self,'media_base_url',None),file_previews=dict(self.preview_names),
                    timelapse_removed=self.timelapse_removed)

    async def get(self,path,params):
        if path == '/server/history/list' and params == {'limit': '100', 'order': 'desc'}:
            return {'result': {'jobs': list(self.history_jobs.values())}}
        if path == '/printer/print/preparation_options' and not params:
            result = {key: self.app_status[key] for key in
                      ('enableSelfTest', 'autoLeveling', 'chatteringOpt', 'opGcodeFile', 'printId')
                      if key in self.app_status}
            if getattr(self, 'media_assets', None):
                filename = self._status['print_stats']['filename'] or 'fixture_cube.gcode'
                result['printFileImg'] = self.preview_names.get(filename, 'fixture_cube.png')
            return {'result': result}
        if path=='/printer/objects/query' and params in ({'configfile':'settings'},{'configfile':'settings','webhooks':'state'}):
            settings = deepcopy(self.printer_settings)
            settings['cloud_manual_motion'] = {'enabled': True}
            settings['ptc_power_limiter'] = {'chamber': 'heater_generic chamber_heater'}
            settings['gcode_macro _k2_override_limits'] = {
                'variable_max_speed_percent': self.speed_max_percent,
                'variable_max_flow_percent': self.flow_max_percent,
            }
            return {'result':{'status':{'configfile':{'settings':settings},
                                      **({'webhooks':{'state':'ready'}} if 'webhooks' in params else {})}}}

        if path=='/server/files/metadata' and set(params)=={'filename'}:
            name=params['filename']
            if name not in self.files:raise BackendError('Fixture file unavailable')
            if name not in self.preview_names:
                return {'result': dict(self.files[name], filename=name, thumbnails=[])}
            asset=self.preview_names[name]
            thumbnail='.thumbs/'+asset.removesuffix('.png')+'-128x128.png'
            from .media import preview_png
            stored=getattr(self,'media_assets',{}).get(asset)
            image=stored[1] if stored else preview_png()
            if hasattr(self,'media_assets'):
                from .support.catalog_paths import stock_thumbnail_path
                reference=stock_thumbnail_path(name)
                routes = [
                    'downloads/' + prefix + '/' + alias
                    for prefix in ('thumbnail', 'humbnail')
                    for alias in (reference, 'humbnail/' + reference)
                ]
                parent = PurePosixPath(name).parent
                legacy = str(PurePosixPath('humbnail') / parent / thumbnail)
                routes.extend('downloads/' + prefix + '/' + legacy for prefix in ('thumbnail', 'humbnail'))
                if parent.parts:
                    routes.append(str(PurePosixPath('gcodes') / parent / thumbnail))
                for route in routes:
                    self.media_assets[route] = ('image/png', image)
                    self.thumbnail_exports.pop(route, None)
                    self.thumbnail_exports[route] = None
                while len(self.thumbnail_exports) > 384:
                    expired = next(iter(self.thumbnail_exports))
                    self.thumbnail_exports.pop(expired)
                    self.media_assets.pop(expired, None)
            return {'result':dict(self.files[name],filename=name,thumbnails=[
                {'relative_path':thumbnail,'width':128,'height':128,'size':len(image)}])}
        if path == '/server/files/list' and params == {'root': 'timelapse'}:
            clip = getattr(self, 'media_assets', {}).get('fixture_timelapse.mp4')
            if not clip or self.timelapse_removed:
                return {'result': []}
            return {'result': [{
                'path': 'fixture_timelapse.mp4', 'media_path': 'fixture_timelapse.mp4', 'size': len(clip[1]),
                'modified': 1785508800, 'permissions': 'rw',
                'print_id': '0123456789abcdef01234567',
                'history_thumbnail': 'gcodes/.thumbs/fixture_cube-128x128.png',
                'gcode_file': 'fixture_cube.gcode', 'gcode_name': 'Fixture cube', 'duration': 3,
                'start': '2026-11-28_12-00-00', 'end': '2026-11-28_12-02-00',
            }]}
        if path=='/server/files/list' and params=={'root':'gcodes'}:
            return {'result':deepcopy(list(self.files.values()))}
        unavailable = self.inactive_peripherals
        if path == '/printer/objects/query' and valid_status_query(params) and unavailable.intersection(params):
            params = {key: value for key, value in params.items() if key not in unavailable}
            if not params:
                return {'result': {'status': {}}}
        return await super().get(path,params)

    def native_cfs_request(self, endpoint, request):
        if self.schema != 'native-v1' or not isinstance(request, dict) or type(request.get('api_version')) is not int or request['api_version'] != 1:
            raise BackendError('Unsupported fixture CFS API')
        topology = 'fixture-cfs-topology'
        request_id = f'fixture:{self.cfs_request}'
        result = {'ok': True, 'api_version': 1, 'topology': topology}
        if endpoint == 'info' and set(request) == {'api_version'}:
            return {'result': dict(result, backend_ready=True, next_request_id=request_id)}
        if endpoint == 'result' and set(request) == {'api_version', 'request_id'}:
            operation = self.cfs_results.get(request['request_id'])
            if operation is None:
                raise BackendError('Unknown fixture CFS operation')
            return {'result': dict(result, operation=operation)}
        slot = request.get('slot')
        if slot == 'external':
            index, label = 4, 'R1A'
        elif type(slot) is int and 0 <= slot < 4:
            index, label = slot, 'T1' + 'ABCD'[slot]
        else:
            raise BackendError('Unknown fixture CFS slot')
        if endpoint == 'profile':
            revision = str(self.cfs_profile_revisions.get(index, 0))
            if 'changes' in request:
                changes = request['changes']
                if (set(request) != {'api_version', 'slot', 'changes', 'if_revision', 'topology'}
                        or request['if_revision'] != revision or request['topology'] != topology
                        or not isinstance(changes, dict) or not changes
                        or not set(changes) <= {'brand', 'name', 'material', 'color', 'temperature_min', 'temperature_max', 'pressure_advance'}):
                    raise BackendError('Invalid fixture profile edit')
                current = self._status['box']['slots'][index]
                profile = {key: current[key] for key in ('brand', 'name', 'material', 'color')}
                profile.update(changes)
                if (any(not isinstance(value, str) or len(value) > 128 or any(ord(c) < 32 or ord(c) == 127 for c in value)
                        for value in profile.values()) or re.fullmatch(r'(?:[0-9A-Fa-f]{6})?', profile['color']) is None):
                    raise BackendError('Invalid fixture profile fields')
                if index == 4:
                    self.external_spool.update(profile)
                else:
                    self.material_edits[index] = (profile['material'], profile['color'], profile['name'])
                details = self.material_details.setdefault(label, {})
                details['brand'] = profile['brand']
                details.update({k: changes[k] for k in ('temperature_min', 'temperature_max', 'pressure_advance') if k in changes})
                self.cfs_profile_revisions[index] = int(revision) + 1
                revision = str(self.cfs_profile_revisions[index])
                self.advance(self.elapsed)
            elif set(request) != {'api_version', 'slot'}:
                raise BackendError('Invalid fixture profile request')
            else:
                self.application_action({'action': 'inspect_slot', 'value': label})
            current = self._status['box']['slots'][index]
            profile = {key: current[key] for key in ('brand', 'name', 'material', 'color')}
            low, high = {'PLA': ('190', '230'), 'PETG': ('230', '250'), 'ABS': ('240', '260')}.get(profile['material'], ('190', '230'))
            profile.update(temperature_min=low, temperature_max=high, pressure_advance='0.04', edit_status=1)
            details = self.material_details.get(label, {})
            profile.update({k: details[k] for k in ('temperature_min', 'temperature_max', 'pressure_advance') if k in details})
            return {'result': dict(result, profile=profile, revision=revision)}
        if (endpoint != 'submit' or request.get('topology') != topology or request.get('request_id') != request_id
                or set(request) - {'api_version', 'slot', 'request_id', 'topology', 'operation', 'temperature'}):
            raise BackendError('Invalid fixture operation request')
        operation = request.get('operation')
        record = {'request_id': request_id, 'state': 'accepted'}
        if operation == 'rfid_refresh' and index != 4 and 'temperature' not in request:
            self.application_action({'action': 'rfid', 'value': label})
            record['state'] = 'succeeded'
        elif operation in ('load', 'unload'):
            if operation == 'unload' and self._status['box']['loaded_slot'] != index:
                record.update(state='failed', error={'message': '[BOX]: Loaded slot changed before unload'})
            else:
                self.application_action({'action': 'feed', 'value': {
                    'feed': int(operation == 'load'), 'cId': label, 'temperature': request.get('temperature', 0),
                }})
                self.filament_operation['request_id'] = request_id
                record['state'] = 'running'
                record['progress'] = {'steps': [{'name': operation, 'state': 'active'}]}
        else:
            raise BackendError('Unsupported fixture CFS operation')
        self.cfs_results[request_id] = record
        if len(self.cfs_results) > 16:
            self.cfs_results.pop(next(iter(self.cfs_results)))
        self.cfs_request += 1
        return {'result': dict(result, operation={'request_id': request_id, 'state': 'accepted'})}

    async def post(self,path,payload):
        if not isinstance(payload,dict):raise BackendError('Expected object payload')
        if path.startswith('/printer/box/api/') and set(payload) == {'request'}:
            return self.native_cfs_request(path.removeprefix('/printer/box/api/'), payload['request'])
        job=self._status['print_stats']
        if path == '/printer/print/preparation_options':
            if 'printId' in payload:
                identifier = payload['printId']
                if (not set(payload) <= {'printId', 'enableSelfTest'} or
                        not isinstance(identifier, str) or len(identifier) > 255 or
                        any(ord(c) < 32 for c in identifier) or
                        ('enableSelfTest' in payload and
                         (type(payload['enableSelfTest']) is not int or payload['enableSelfTest'] not in (0, 1)))):
                    raise BackendError('Invalid print preparation options')
                return self.application_action({'action': 'print_options', 'value': payload})
            allowed = {'enableSelfTest', 'autoLeveling', 'chatteringOpt'}
            keys = set(payload)
            if not keys <= allowed or (len(keys) != 1 and keys != {'autoLeveling', 'chatteringOpt'}) or any(
                type(value) is not int or value not in (0, 1) for value in payload.values()
            ):
                raise BackendError('Invalid preparation options')
            return self.application_action({'action': 'options', 'value': payload})
        if path=='/emulator/action':return self.application_action(payload)
        if path=='/emulator/material':
            from .support.cfs_wire import CFSSlotDetail
            try:
                detail=CFSSlotDetail(**payload);detail.wire()
                if detail.c_id not in ('R1A','T0A') and not re.fullmatch(r'T1[A-D]',detail.c_id):raise ValueError()
            except (TypeError,ValueError):raise BackendError('Invalid fixture material profile') from None
            color=detail.color.removeprefix('#FF')
            if re.fullmatch(r'[0-9A-Fa-f]{6}',color) is None:raise BackendError('Invalid fixture RGB color')
            if detail.c_id in ('R1A','T0A'):
                self.external_spool.update(material=detail.filament_type,color=color,name=detail.name)
                self.material_details['R1A']=dict(payload,c_id='R1A')
            else:
                index=ord(detail.c_id[-1])-ord('A')
                self.material_edits[index]=(detail.filament_type,color,detail.name)
                self.material_details[detail.c_id]=dict(payload)
            self.advance(self.elapsed)
            return {'result':'ok'}
        if path == '/server/files/upload' and set(payload) == {'filename', 'size', 'tools', 'data'}:
            name, size = payload['filename'], payload['size']
            if (not isinstance(name, str) or len(name) > 255
                    or re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_. +#-]*\.gcode', name, re.IGNORECASE) is None
                    or name in self.files or type(size) is not int or not 0 < size <= 65536
                    or len(self.files) >= 128):
                raise BackendError('Invalid or conflicting fixture upload')
            self.files[name] = {'path': name, 'size': size, 'modified': int(1700000000 + self.elapsed),
                                'permissions': 'rw'}
            self.file_tools[name] = payload['tools']
            if hasattr(self, 'media_assets'):
                self.media_assets['gcodes/' + name] = ('application/octet-stream', payload['data'])
            return {'item': {'path': name, 'root': 'gcodes'}}
        if path=='/server/files/move' and set(payload)=={'source','dest'}:
            from .support.catalog_paths import relative_path
            source,dest=payload['source'],payload['dest']
            if not all(isinstance(v,str) and v.startswith('gcodes/') for v in (source,dest)):
                raise BackendError('Invalid fixture file root')
            source,dest=relative_path(source[7:]),relative_path(dest[7:])
            if source not in self.files or dest in self.files:raise BackendError('Invalid virtual file move')
            if job['state'] in ('printing','paused') and job['filename']==source:raise BackendError('Virtual file is printing')
            if source in self.preview_names:
                self.preview_names[dest]=self.preview_names.pop(source)
            self.files[dest]=dict(self.files.pop(source),path=dest)
            assets = getattr(self, 'media_assets', {})
            if asset := assets.pop('gcodes/' + source, None):
                assets['gcodes/' + dest] = asset
            if source in self.file_tools:
                self.file_tools[dest] = self.file_tools.pop(source)
            return {'result':{'action':'move_file','source_item':{'root':'gcodes','path':source},
                              'item':{'root':'gcodes','path':dest}}}
        if path in ('/printer/print/pause','/printer/print/resume','/printer/print/cancel') and not payload:
            state={'/printer/print/pause':'paused','/printer/print/resume':'printing',
                   '/printer/print/cancel':'cancelled'}[path]
            if state=='paused' and job['state']!='printing':raise BackendError('No simulated print to pause')
            if state=='printing' and job['state']!='paused':raise BackendError('No paused simulated print')
            self.manual_job=state;job['state']=state
            if state=='cancelled':
                self.manual_print_active=False
                self.manual_until=self.elapsed+60
                for heater in ('extruder','heater_bed','heater_generic chamber_heater'):
                    self._status[heater]['target']=0
            return {'result':'ok'}
        if path=='/printer/print/start' and set(payload)=={'filename'}:
            if payload['filename'] not in self.files:raise BackendError('Unknown virtual file')
            if job['state'] in ('printing','paused'):raise BackendError('Simulated printer is busy')
            self.app_status['opGcodeFile']='printbox:/local/'+payload['filename']
            if 'printId' in self.options:self.app_status['printId']=self.options['printId']
            self.manual_job='printing';self.progress=0.;self.manual_print_active=True
            self.manual_print_ends=self.elapsed+90;self.manual_until=self.manual_print_ends
            materials=self.options.get('filamentsList',[])
            if materials:self.loaded_override=materials[0]['cId']
            self.advance(self.elapsed)
            job.update(state='printing',filename=payload['filename'],print_duration=0.)
            for heater,target in (('extruder',210),('heater_bed',60),('heater_generic chamber_heater',40)):
                self._status[heater]['target']=min(target,self.printer_settings[heater]['max_temp'])
            return {'result':'ok'}
        if path=='/printer/gcode/script' and set(payload)=={'script'} and isinstance(payload['script'],str):
            script=payload['script']
            mapped = re.fullmatch(
                r'BOX_PRINT_(INFO|START) FILENAME="([A-Za-z0-9][A-Za-z0-9_./ -]*\.gcode)"(?: MAP=([0-9:,]+))?',
                script,
            )
            if mapped and self.schema == 'native-v1':
                operation, name, pairs = mapped.groups()
                if name not in self.files or job['state'] in ('printing', 'paused'):
                    raise BackendError('Missing file or simulated printer busy')
                tools = self.file_tools.get(name, [])
                if operation == 'INFO' and pairs is None:
                    self._status['box']['print_info'] = {'filename': name, 'tools': deepcopy(tools)}
                    return {'result': 'ok'}
                if operation != 'START' or not pairs or not tools:
                    raise BackendError('Invalid simulated print mapping')
                entries = pairs.split(',')
                if len(entries) != len(tools) or any(not re.fullmatch(r'(?:[0-9]|1[0-5]):[0-4]', entry) for entry in entries):
                    raise BackendError('Invalid simulated print mapping')
                assignments = dict(tuple(map(int, entry.split(':'))) for entry in entries)
                if assignments.keys() != {tool['tool'] for tool in tools}:
                    raise BackendError('Missing or repeated tool')
                if any(slot < 4 and not self._status['box']['slots'][slot]['present'] for slot in assignments.values()):
                    raise BackendError('Simulated slot is empty')
                result = await self.post('/printer/print/start', {'filename': name})
                first = assignments[min(assignments)]
                self.loaded_override = 'R1A' if first == 4 else 'T1' + 'ABCD'[first]
                self.advance(self.elapsed)
                return result
            rfid = re.fullmatch(r'_BOX_SET_RFID_(INSERT|STARTUP)_READING ENABLE=([01])', script)
            if rfid and self.schema == 'native-v1':
                self._status['box'][f'rfid_{rfid[1].lower()}_reading_enabled'] = rfid[2] == '1'
                return {'result': 'ok'}
            preload = {
                'BOX_SET_PRE_LOADING ACTION=CLOSE': ('cAutoFeed', 0),
                'BOX_SET_PRE_LOADING ACTION=OPEN': ('cAutoFeed', 1),
                'BOX_SET_PRE_LOADING POWER_ON=DISABLE': ('cSelfTest', 0),
                'BOX_SET_PRE_LOADING POWER_ON=ENABLE': ('cSelfTest', 1),
            }.get(script)
            if preload and self.schema == 'native-v1':
                key, value = preload
                self._status['box']['cloud_cfs_settings'][key] = value
                return {'result': 'ok'}
            if script in ('G28', 'G28 X Y', 'G28 Z'):
                return self.application_action({'action': 'home', 'value': script.split()[1:] or ['X', 'Y', 'Z']})
            move = re.fullmatch(r'G0 ([XYZ])(-?(?:0|[1-9][0-9]{0,3})(?:\.[0-9]{1,3})?)(?: F(?:600|3000))?', script)
            if move:
                return self.application_action({'action': 'move', 'value': {'axis': move[1], 'position': float(move[2])}})
            nozzle=re.fullmatch(r'M104 S(0|[1-9][0-9]{0,2})',script)
            if nozzle:
                if int(nozzle[1])>self.printer_settings['extruder']['max_temp']:raise BackendError('Simulated nozzle limit exceeded')
                self._status['extruder']['target']=int(nozzle[1])
                return {'result':'ok'}
            match=re.fullmatch(r'(M140 S|SET_HEATER_TEMPERATURE HEATER=chamber_heater TARGET=)(0|[1-9][0-9]{0,2})',script)
            if match:
                heater,limit=('heater_bed',120) if match[1]=='M140 S' else ('heater_generic chamber_heater',65)
                limit=self.printer_settings[heater]['max_temp']
                if int(match[2])>limit:raise BackendError('Simulated heater limit exceeded')
                self._status[heater]['target']=int(match[2]);return {'result':'ok'}
        result=await super().post(path,payload)
        if path=='/printer/gcode/script':
            if payload['script'].startswith('M220 '):self.motion_overrides.add('speed_factor')
            if payload['script'].startswith('M221 '):self.motion_overrides.add('extrude_factor')
            if payload['script']=='G28':self._status['gcode_move']['gcode_position']=[0.,0.,0.,0.]
        return result

    def _peripheral_script(self,script):
        accepted=super()._peripheral_script(script)
        if accepted:self.peripheral_overrides.add(self.events[-1]['property'])
        return accepted

    async def delete(self,path,params):
        from urllib.parse import unquote
        from .support.catalog_paths import relative_path
        if path == '/server/files/timelapse/fixture_timelapse.mp4' and not params:
            assets = getattr(self, 'media_assets', {})
            if self.timelapse_removed or 'timelapse/fixture_timelapse.mp4' not in assets:
                raise BackendError('Unknown fixture timelapse')
            self.timelapse_removed = True
            assets.pop('timelapse/fixture_timelapse.mp4')
            assets.pop('fixture_timelapse.mp4', None)
            assets.pop('downloads/video/fixture_timelapse.mp4', None)
            return {'result': {'action': 'delete_file', 'item': {
                'root': 'timelapse', 'path': 'fixture_timelapse.mp4',
            }}}
        if path == '/server/history/job' and set(params) == {'uid'}:
            uid = params['uid']
            if uid not in self.history_jobs:
                raise BackendError('Unknown fixture history record')
            del self.history_jobs[uid]
            return {'result': {'deleted_jobs': [uid]}}
        prefix='/server/files/gcodes/'
        if not path.startswith(prefix) or params:
            raise BackendError('Unsupported virtual deletion')
        filename=relative_path(unquote(path[len(prefix):],errors='strict'))
        if filename not in self.files:
            raise BackendError('Unknown virtual file')
        job=self._status['print_stats']
        if job['state'] in ('printing','paused') and job['filename']==filename:
            raise BackendError('Virtual file is printing')
        del self.files[filename]
        getattr(self, 'media_assets', {}).pop('gcodes/' + filename, None)
        self.file_tools.pop(filename, None)
        self.preview_names.pop(filename, None)
        return {'result':{'action':'delete_file','item':{'root':'gcodes','path':filename}}}

    def application_action(self,payload):
        if set(payload)!={'action','value'}:raise BackendError('Invalid fixture operation')
        action,value=payload['action'],payload['value']
        if action in ('inspect_slot','begin_manual'):
            if not self.manual_print_active:
                self.manual_job='standby';self.manual_until=self.elapsed+60
                self.advance(self.elapsed)
        elif action=='rfid':
            if not isinstance(value,str) or not re.fullmatch(r'T1[A-D]',value):raise BackendError('Invalid RFID slot')
            self.rfid_deadlines[value]=self.elapsed+2
            self.advance(self.elapsed)
            self.manual_until=self.elapsed+60
        elif action in ('options','print_options'):
            if not isinstance(value,dict):raise BackendError('Invalid options')
            if 'filamentsList' in value:
                assignments = value['filamentsList']
                if not isinstance(assignments, list) or any(
                    not isinstance(item, dict) or not isinstance(item.get('cId'), str)
                    or not re.fullmatch(r'R1A|T0A|T[1-4][A-D]', item['cId'])
                    for item in assignments
                ):
                    raise BackendError('Invalid filament mapping')
            self.options.update(deepcopy(value))
            self.app_status.update({key:value[key] for key in ('enableSelfTest','autoLeveling','chatteringOpt','cAutoFeed','cSelfTest') if key in value})
        elif action=='feed':
            if not isinstance(value, dict) or set(value) != {'feed', 'cId', 'temperature'}:
                raise BackendError('Invalid filament operation')
            feed, slot, temperature = value['feed'], value['cId'], value['temperature']
            if type(feed) is not int or feed not in (0, 1):
                raise BackendError('Invalid filament operation')
            if not isinstance(slot, str) or not re.fullmatch(r'R1A|T0A|T1[A-D]', slot):
                raise BackendError('Invalid filament slot')
            if type(temperature) is not int or not 0 <= temperature <= self.printer_settings['extruder']['max_temp']:
                raise BackendError('Invalid filament temperature')
            if self._status['print_stats']['state']=='printing':raise BackendError('Printing')
            if self.filament_operation:raise BackendError('Filament operation is busy')
            self.manual_until=self.elapsed+60
            self.filament_operation=dict(value,deadline=self.elapsed+3)
            self._status['extruder']['target']=temperature
            self.app_status.update(feedState=1 if feed else 11,feedStateTemp2=temperature,feedStateProgress=0)
        elif action in ('home','move'):
            if self._status['print_stats']['state']=='printing':raise BackendError('Printing')
            pos=self._status['gcode_move']['gcode_position']
            if action=='home':
                for axis in value:pos['XYZ'.index(axis)]=0.
                homed = set(self._status['toolhead']['homed_axes']) | {axis.lower() for axis in value}
                self._status['toolhead']['homed_axes'] = ''.join(sorted(homed))
            else:
                axis=value['axis'];target=value['position']
                settings=self.printer_settings.get('stepper_'+axis.lower())
                if settings is None:raise BackendError('Axis limits unavailable')
                if not settings.get('position_min',0)<=target<=settings['position_max']:raise BackendError('Axis limit')
                pos['XYZ'.index(axis)]=target
        elif action in ('prepare_file','file_detail'):
            if value['path'] not in self.files:raise BackendError('File unavailable')
            return {'result':{'state':2,'url':value['url'],'progress':100,
                'filamentsList':[{'filamentId':'1','filamentType':'PLA','filamentsColor':'#FFFF0000','cId':'T1A'}],
                'filamentColorUsedList':[1200.0]}}
        elif action=='uploaded_timelapse':
            self.timelapse_uploaded=value['videoId']
        elif action=='remove_timelapse':
            if value['printId']!='0123456789abcdef01234567' or value['file']!=getattr(self,'media_base_url','')+'/fixture_timelapse.mp4':
                raise BackendError('Unknown timelapse')
            self.timelapse_removed=True
        elif action=='timelapses':
            content=[]
            if getattr(self,'media_base_url',None) and value==1 and not self.timelapse_removed:
                content=[{'printId':'0123456789abcdef01234567','gcodeFile':'fixture_cube.gcode',
                    'thumbnail':self.media_base_url+'/gcodes/.thumbs/fixture_cube-128x128.png',
                    'cxy_thumbnail':self.media_base_url+'/gcodes/.thumbs/fixture_cube-128x128.png',
                    'gcodeName':'Fixture cube','start':'2026-11-28_12-00-00','end':'2026-11-28_12-02-00',
                    'elapsefiles':[{'file':self.media_base_url+'/fixture_timelapse.mp4','name':'fixture_timelapse.mp4',
                        'duration':3,'size':len(self.media_assets['fixture_timelapse.mp4'][1]),'upload':1 if self.timelapse_uploaded else 0,
                        **({'videoId':self.timelapse_uploaded,'cloudElapseVideold':self.timelapse_uploaded,
                            'cloudElapseVideoId':self.timelapse_uploaded} if self.timelapse_uploaded else {})}]}]
            return {'result':{'cmd':'getElapseInfor','sn':'PC-EMULATOR','pageNo':value,
                              'content':content,'total_pages':1 if getattr(self,'media_base_url',None) and not self.timelapse_removed else 0,'totalPrint':1 if getattr(self,'media_base_url',None) and not self.timelapse_removed else 0}}
        else:raise BackendError('Unsupported fixture operation')
        return {'result':'ok'}
