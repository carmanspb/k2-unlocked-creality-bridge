"""Recovered stock CFS port wire shape; no native-backend inference.

Every controller/state field must be supplied explicitly by its adapter. This
serializer alone does not enable CFS cloud reporting or material operations.
"""
from dataclasses import dataclass
import math
import re


@dataclass(frozen=True, repr=False)
class CFSPort:
    c_id: str
    attach: bool
    filament_progress: float
    filament_type: str
    color: str
    rfid: str
    selected: bool
    state: int
    edit_status: int
    rfid_state: int
    scrap: int
    remaining_length: float | None

    def wire(self):
        strings = {'cId': self.c_id, 'filamentType': self.filament_type,
                   'filamentsColor': self.color, 'rfid': self.rfid}
        for value in strings.values():_wire_text(value)
        if type(self.attach) is not bool or type(self.selected) is not bool:
            raise ValueError('Invalid CFS wire boolean')
        states = dict(state=self.state, editStatus=self.edit_status,
                      rfidState=self.rfid_state, scrap=self.scrap)
        if any(type(value) is not int or not -2**31 <= value < 2**31
               for value in states.values()):
            raise ValueError('Invalid CFS wire integer')
        progress = _decimal(self.filament_progress)
        remaining = (None if self.remaining_length is None
                     else _decimal(self.remaining_length))
        result = dict(cId=strings['cId'], attach=self.attach, filamentProgress=progress,
                      filamentType=strings['filamentType'], filamentsColor=strings['filamentsColor'],
                      rfid=strings['rfid'], selected=self.selected, **states)
        # Stock tests the original double against 0.1 before formatting it.
        if remaining is not None and self.remaining_length > 0.1:
            result['remaining_length'] = remaining
        return result


def _decimal(value):
    if type(value) not in (int, float):
        raise ValueError('Invalid CFS wire number')
    try:
        if not math.isfinite(value) or abs(value) > 1e12:
            raise ValueError('Invalid CFS wire number')
    except OverflowError:
        raise ValueError('Invalid CFS wire number') from None
    # Stock uses fixed precision 2 with json_object_new_double_s. Consumers see
    # the formatted decimal; JSON whitespace/trailing zeros are not reproduced.
    return float(format(value, '.2f'))


@dataclass(frozen=True, repr=False)
class CFSRack:
    available: bool
    filament: CFSPort | None

    def wire(self):
        if type(self.available) is not bool:
            raise ValueError('Invalid CFS rack availability')
        if not self.available:
            if self.filament is not None:
                raise ValueError('Unavailable CFS rack has filament data')
            return {}
        if not isinstance(self.filament, CFSPort):
            raise ValueError('Available CFS rack requires filament data')
        result = self.filament.wire()
        del result['scrap']  # The external rack serializer has no scrap field.
        return result


@dataclass(frozen=True, repr=False)
class CFSBinStatus:
    """Stock optional controller record inside cfsList[].materialBinStatus.

    Values are explicit controller readings, not inferred dryer capabilities.
    Recovered from app-server's box serializer at 0x3e2a0–0x3ebe4.
    """
    addr: int
    num: int
    target_temp: int
    temperature: int
    dry_and_humidity: int
    total_time: int
    left_time: int
    mode: int
    auto_dry_enable: int
    auto_humidity_enable: int
    progress: int
    humidity_fan_on: int

    def wire(self):
        result = dict(addr=self.addr, num=self.num, targetTemp=self.target_temp,
                      temperature=self.temperature, dryAndHumidity=self.dry_and_humidity,
                      totalTime=self.total_time, leftTime=self.left_time, mode=self.mode,
                      autoDryEnable=self.auto_dry_enable,
                      autoHumidityEnable=self.auto_humidity_enable,
                      progress=self.progress, humidityFanOn=self.humidity_fan_on)
        if any(type(value) is not int or not -2**31 <= value < 2**31
               for value in result.values()):
            raise ValueError('Invalid CFS bin integer')
        return result


@dataclass(frozen=True, repr=False)
class CFSBox:
    ports: tuple[CFSPort, ...]
    humidity: int
    drier_state: int
    sn: str
    ac: int
    type: str
    temperature: float | None = None
    material_bins: tuple[CFSBinStatus, ...] | None = None

    def wire(self):
        if (not isinstance(self.ports, tuple) or len(self.ports) > 16
                or any(not isinstance(port, CFSPort) for port in self.ports)):
            raise ValueError('Invalid CFS box ports')
        if any(type(value) is not int or not 0 <= value <= 65535
               for value in (self.humidity, self.drier_state)):
            raise ValueError('Invalid CFS box uint16')
        if type(self.ac) is not int or not -2**31 <= self.ac < 2**31:
            raise ValueError('Invalid CFS box ac')
        for text in (self.sn, self.type):_wire_text(text)
        result=dict(portList=[port.wire() for port in self.ports],
                    humidity=self.humidity, drierState=self.drier_state,
                    sn=self.sn, ac=self.ac, type=self.type)
        # Explicit TK compatibility extension, not part of the stock prefix.
        if self.temperature is not None:result['cfsTemp']=_decimal(self.temperature)
        if self.material_bins is not None:
            if (not isinstance(self.material_bins, tuple) or len(self.material_bins) > 16
                    or any(not isinstance(item, CFSBinStatus) for item in self.material_bins)):
                raise ValueError('Invalid CFS bin inventory')
            result['materialBinStatus'] = [item.wire() for item in self.material_bins]
        return result


@dataclass(frozen=True, repr=False)
class CFSRefillGroup:
    """Positional same_material row consumed by CFSSameMaterial.fromList."""
    material_key: str
    color: str
    ports: tuple[str, ...]
    material_type: str

    def wire(self):
        for value in (self.material_key,self.color,self.material_type):_wire_text(value)
        if (not isinstance(self.ports,tuple) or not 2<=len(self.ports)<=64
                or len(set(self.ports))!=len(self.ports)
                or any(not isinstance(p,str) or not re.fullmatch(r'T[1-4][A-D]',p) for p in self.ports)
                or not re.fullmatch(r'#[0-9A-Fa-f]{8}',self.color)):
            raise ValueError('Invalid CFS refill group')
        return [self.material_key,self.color,list(self.ports),self.material_type]


@dataclass(frozen=True, repr=False)
class CFSInventory:
    auto_refill: int
    same_material: tuple[tuple[str, ...] | CFSRefillGroup, ...] | None
    name: str | None
    rack: CFSRack
    boxes: tuple[CFSBox, ...]

    def wire(self):
        if type(self.auto_refill) is not int or not 0 <= self.auto_refill <= 255:
            raise ValueError('Invalid CFS auto-refill byte')
        if not isinstance(self.rack, CFSRack):raise ValueError('Invalid CFS rack')
        if (not isinstance(self.boxes, tuple) or len(self.boxes) > 16
                or any(not isinstance(box, CFSBox) for box in self.boxes)):
            raise ValueError('Invalid CFS box inventory')
        result = dict(autoRefill=self.auto_refill)
        if self.same_material is not None:
            if (not isinstance(self.same_material, tuple) or len(self.same_material) > 64
                    or any(not isinstance(group,CFSRefillGroup) and (not isinstance(group, tuple) or len(group) > 64)
                           for group in self.same_material)):
                raise ValueError('Invalid CFS material grouping')
            for group in self.same_material:
                if not isinstance(group,CFSRefillGroup):
                    for member in group:_wire_text(member)
            result['same_material'] = [group.wire() if isinstance(group,CFSRefillGroup) else list(group)
                                       for group in self.same_material]
        if self.name is not None:
            _wire_text(self.name)
            if self.name:result['cfsName'] = self.name
        result['rackFilament'] = self.rack.wire()
        result['cfsList'] = [box.wire() for box in self.boxes]
        return result


def _wire_text(value):
    if (not isinstance(value, str) or len(value) > 256
            or any(ord(c) < 32 or ord(c) == 127 for c in value)):
        raise ValueError('Invalid CFS wire string')
    try:value.encode('utf-8')
    except UnicodeError:raise ValueError('Invalid CFS wire string') from None


@dataclass(frozen=True,repr=False)
class CFSSlotDetail:
    c_id: str
    brand: str
    name: str
    filament_type: str
    color: str
    nozzle_min: str
    nozzle_max: str
    pressure_advance: str
    edit_status: int

    def wire(self):
        if not isinstance(self.c_id,str) or not re.fullmatch(r'(?:R1A|T0A|T[1-4][A-D])',self.c_id):
            raise ValueError('Invalid CFS detail slot')
        result={'cId':self.c_id,'cBrandName':self.brand,'name':self.name,
                'filamentType':self.filament_type,'filamentsColor':self.color,
                'nozzleTempMin':self.nozzle_min,'nozzleTempMax':self.nozzle_max,
                'cPressureAdvance':self.pressure_advance}
        for value in result.values():_wire_text(value)
        if type(self.edit_status) is not int or not -2**31<=self.edit_status<2**31:
            raise ValueError('Invalid CFS detail edit status')
        result['editStatus']=self.edit_status
        return result
