"""In-memory Moonraker fixture for coordinated PC-side cloud experiments.

No socket, URL, subprocess, serial, camera or printer connection exists here.
Values and accessories are explicitly synthetic, not a replica of user hardware.
"""
from collections import deque
from copy import deepcopy
import math
import re

from .errors import BackendError
from .status_query import valid_status_query


class PCSimulatorTransport:
    def __init__(self, cfs_schema='native-v1', peripheral_profile=None, speed_max_percent=None, flow_max_percent=None, enable_cfs_settings=False, enable_homing=False):
        if cfs_schema not in ('native-v1','stock-t1'):raise BackendError('Unknown simulated CFS schema')
        if peripheral_profile not in (None, 'stock-k2', 'native-k2'):
            raise BackendError('Unknown simulated peripheral profile')
        self.peripheral_profile = peripheral_profile
        if speed_max_percent is not None and (type(speed_max_percent) is not int
                                              or not 1 <= speed_max_percent < 2**31):
            raise BackendError('Invalid simulated speed limit')
        self.speed_max_percent = speed_max_percent
        if flow_max_percent is not None and (type(flow_max_percent) is not int
                                             or not 1 <= flow_max_percent < 2**31):
            raise BackendError('Invalid simulated flow limit')
        self.flow_max_percent = flow_max_percent
        if type(enable_cfs_settings) is not bool or (enable_cfs_settings and cfs_schema != 'native-v1'):
            raise BackendError('Explicit native simulated CFS settings capability required')
        self.enable_cfs_settings = enable_cfs_settings
        if type(enable_homing) is not bool:raise BackendError('Explicit simulated homing capability required')
        self.enable_homing = enable_homing
        self._status = {
            'webhooks':{'state':'ready'},
            'extruder': {'temperature': 25.0, 'target': 0.0},
            'heater_bed': {'temperature': 26.0, 'target': 0.0},
            'heater_generic chamber_heater': {'temperature': 27.0, 'target': 0.0},
            'print_stats': {'state': 'standby', 'filename': '', 'print_duration': 0.0,
                            'info': {'current_layer': None, 'total_layer': None}},
            'virtual_sdcard': {'progress': 0.0},
            'box': {'api_version': 1, 'api_revision': 6, 'data_ready': True,
                    'driver_ready': True, 'loaded_slot': -1, 'runout_swap_enabled': False,
                    'boxes': [{'address': 1, 'online': True, 'slots': [0, 1, 2, 3],
                               'temp_c': 30.0, 'humidity_pct': 45}],
                    'slots': [self._slot(i) for i in range(5)]},
        }
        self._status.update({
            'toolhead': {'homed_axes': ''},
            'gcode_move': {'speed_factor':1.0,'extrude_factor':1.0,'gcode_position':[1.0,2.0,3.0,0.0], 'absolute_coordinates':True},
            'output_pin fan0':{'value':0.0},'output_pin fan1':{'value':0.0},
            'output_pin fan2':{'value':0.0},'output_pin LED':{'value':1.0},
            'gcode_macro PRINTER_PARAM':{'fan0_min':25,'fan1_min':50,'fan2_min':100},
        })
        self._status.update({'fan': {'speed': 0.0},
            'fan_generic auxiliary_fan': {'speed': 0.0},
            'temperature_fan chamber_exhaust_fans': {'speed': 0.0},
            'output_pin chamber_led': {'value': 1.0}})
        if cfs_schema=='stock-t1':
            self._status['box']=self._stock_cfs()
        self.events = deque(maxlen=128)

    @staticmethod
    def _slot(index):
        return dict(index=index, present=index in (0, 4), loaded=False,
                    external=index == 4, material='PLA' if index == 0 else '',
                    color='FF0000' if index == 0 else '', brand='', name='',
                    rfid_percent=None if index == 4 else 0)

    @staticmethod
    def _stock_cfs():
        from .status_query import STRING_FIELDS, ARRAY_FIELDS
        value=dict(filament=0,state='SIMULATED',auto_refill=0,enable=1,filament_useup=0,
                   same_material=[],map={f'T{n}{letter}':'' for n in range(1,5) for letter in 'ABCD'})
        for n in range(1,5):
            unit={key:'' for key in STRING_FIELDS}
            unit.update({key:['']*4 for key in ARRAY_FIELDS})
            # Explicit simulated model profile, no fabricated hardware serial/RFID.
            unit.update(state='connect' if n==1 else 'disconnect',uuid='',
                        type='MF003' if n==1 else '',dry_and_humidity='45' if n==1 else '')
            value[f'T{n}']=unit
        return value

    def set_simulated_reading(self, heater, temperature):
        if heater not in ('extruder', 'heater_bed', 'heater_generic chamber_heater'):
            raise BackendError('Unknown simulated heater')
        if (type(temperature) not in (int, float) or not math.isfinite(temperature)
                or not -100 <= temperature <= 500):
            raise BackendError('Invalid simulated reading')
        self._status[heater]['temperature'] = temperature

    async def get(self, path, params):
        if path == '/server/files/list' and params == {'root': 'gcodes'}:
            return {'result': []}  # No actual user files are read or exposed.
        if path != '/printer/objects/query' or not valid_status_query(params):
            raise BackendError('Unsupported simulated query')
        result = {}
        for name, fields in params.items():
            if name not in self._status:
                raise BackendError('Simulated object unavailable')
            source = self._status[name]
            result[name] = {field: deepcopy(source[field]) for field in fields.split(',') if field in source}
        return {'result': {'status': result}}

    async def post(self, path, payload):
        if path == '/printer/gcode/script' and isinstance(payload, dict) and set(payload) == {'script'}:
            script = payload['script']
            if script == 'G28':
                if not self.enable_homing:raise BackendError('Simulated homing capability disabled')
                self.events.append({'operation': 'simulated_homing_request'})
                return {'result': 'ok'}
            if script in ('_BOX_SET_RUNOUT_SWAP ENABLE=0', '_BOX_SET_RUNOUT_SWAP ENABLE=1'):
                if not self.enable_cfs_settings:
                    raise BackendError('Simulated CFS settings capability disabled')
                self._status['box']['runout_swap_enabled'] = script.endswith('=1')
                self.events.append({'operation': 'simulated_auto_refill', 'enabled': script.endswith('=1')})
                return {'result': 'ok'}
            if self._peripheral_script(script):
                return {'result': 'ok'}
            speed = re.fullmatch(r'M220 S([1-9][0-9]{0,9})', script) if isinstance(script, str) else None
            if speed is not None and self.speed_max_percent is not None and int(speed[1]) <= self.speed_max_percent:
                self._status['gcode_move']['speed_factor'] = int(speed[1])/100
                self.events.append({'operation': 'simulated_speed_percent', 'percent': int(speed[1])})
                return {'result': 'ok'}
            flow = re.fullmatch(r'M221 S([1-9][0-9]{0,9})', script) if isinstance(script, str) else None
            if flow is not None and self.flow_max_percent is not None and int(flow[1]) <= self.flow_max_percent:
                self._status['gcode_move']['extrude_factor'] = int(flow[1])/100
                self.events.append({'operation': 'simulated_flow_percent', 'percent': int(flow[1])})
                return {'result': 'ok'}
            match = re.fullmatch(r'M104 S(0|[1-9][0-9]{0,2})', script) if isinstance(script, str) else None
            if match is None or int(match[1]) > 300:
                raise BackendError('Unsupported simulated heater request')
            self._status['extruder']['target'] = int(match[1])
            self.events.append({'operation': 'simulated_nozzle_target', 'target': int(match[1])})
            return {'result': 'ok'}
        # Job/CFS changes need explicit simulation contracts; arbitrary G-code,
        # URLs, device paths, print files and controller commands are rejected.
        raise BackendError('Unsupported simulated operation')

    def _peripheral_script(self, script):
        if self.peripheral_profile is None or not isinstance(script, str):
            return False
        from .peripheral_controls import PROPERTIES, stock_script, native_k2_script
        builder = stock_script if self.peripheral_profile == 'stock-k2' else native_k2_script
        for key in PROPERTIES:
            for percent in range(101):
                if builder(key, percent) != script:
                    continue
                if self.peripheral_profile == 'stock-k2':
                    if key == 'led':
                        self._status['output_pin LED']['value'] = percent / 100
                    else:
                        from .peripheral_controls import FAN_INDEX
                        index = FAN_INDEX[key]
                        minimum = self._status['gcode_macro PRINTER_PARAM'][f'fan{index}_min']
                        duty = int(script.split(' S')[1].split(' ')[0])
                        self._status[f'output_pin fan{index}']['value'] = (
                            (minimum + (255-minimum)*duty/255)/255 if duty else 0.0)
                else:
                    if key == 'modelFanPct':
                        self._status['fan']['speed'] = int(script.split(' S')[1])/255
                    elif key == 'auxiliaryFanPct':
                        self._status['fan_generic auxiliary_fan']['speed'] = percent/100
                    elif key == 'caseFanPct':
                        # Generated fixture assumes no automatic cooling demand.
                        # It does not model the backend temperature controller.
                        self._status['temperature_fan chamber_exhaust_fans']['speed'] = percent/100
                    else:
                        self._status['output_pin chamber_led']['value'] = percent/100
                self.events.append({'operation': 'simulated_peripheral', 'property': key, 'percent': percent})
                return True
        return False


class SimulatedCFSInventorySource:
    """Explicit generated cloud-view fixture, never derived from real hardware."""
    def __init__(self,temperature=None):
        self.temperature=temperature
        self._edits={}

    async def snapshot(self):
        from .cfs_wire import CFSPort,CFSBox,CFSRack,CFSInventory
        ports=tuple(CFSPort(f'T1{letter}',True,progress,material,color,'',False,
                            1,0,1,0,None)
                    for letter,progress,material,color in (
                        ('A',1.0,'PLA','#FFFF0000'),('B',.8,'PETG','#FF00FF00'),
                        ('C',.6,'ABS','#FF0000FF'),('D',.4,'PLA','#FFFFFFFF')))
        from dataclasses import replace
        ports=tuple(replace(port,filament_type=self._edits[port.c_id].filament_type,
                            color=self._edits[port.c_id].color) if port.c_id in self._edits else port
                    for port in ports)
        return CFSInventory(0,(), 'MF003',CFSRack(False,None),
                            (CFSBox(ports,45,0,'',0,'MF003',temperature=self.temperature),))


    async def slot_detail(self,c_id):
        from .cfs_wire import CFSSlotDetail
        inventory=await self.snapshot()
        port=next((port for box in inventory.boxes for port in box.ports if port.c_id==c_id),None)
        if port is None:raise BackendError('Simulated CFS slot unavailable')
        if c_id in self._edits:return self._edits[c_id]
        limits={'PLA':('190','230'),'PETG':('230','250'),'ABS':('240','260')}
        low,high=limits[port.filament_type]
        return CFSSlotDetail(c_id,'PC simulation','Simulated '+port.filament_type,
                             port.filament_type,port.color,low,high,'0.04',port.edit_status)


    async def edit_profile(self,detail, *, allow_dispatch=None):
        from .cfs_wire import CFSSlotDetail
        if not isinstance(detail,CFSSlotDetail):raise BackendError('Invalid simulated material edit')
        if not callable(allow_dispatch) or not allow_dispatch():
            raise BackendError('CFS edit dispatch permission is required')
        inventory=await self.snapshot()
        if not any(port.c_id==detail.c_id for box in inventory.boxes for port in box.ports):
            raise BackendError('Simulated material slot unavailable')
        if not allow_dispatch():raise BackendError('Cloud session changed before CFS edit')
        self._edits[detail.c_id]=detail
