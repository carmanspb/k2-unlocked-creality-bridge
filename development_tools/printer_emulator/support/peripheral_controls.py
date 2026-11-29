"""Recognize the peripheral commands used by the synthetic backend."""

import re

from .errors import BackendError


FAN_INDEX = {'modelFanPct': 0, 'caseFanPct': 1, 'auxiliaryFanPct': 2}

PROPERTIES = frozenset((*FAN_INDEX, 'led'))

_FAN_DUTIES = frozenset(255 if value == 100 else int(value / 100.0 * 255.0)
                       for value in range(101))

_FAN_SCRIPT = re.compile(r'M106 (?:P[012] S(0|[1-9][0-9]{0,2}) F1|S(0|[1-9][0-9]{0,2}))')

_RATIO_SCRIPT = re.compile(
    r'(?:SET_PIN PIN=(?:LED|chamber_led) VALUE=|'
    r'SET_FAN_SPEED FAN=auxiliary_fan SPEED=|'
    r'SET_TEMPERATURE_FAN_MANUAL_SPEED TEMPERATURE_FAN=chamber_exhaust_fans SPEED=)'
    r'(?:0\.[0-9]{2}|1\.00)')

def valid_peripheral_script(script):
    """Recognize exactly the builders' finite language without rebuilding it."""
    if not isinstance(script, str): return False
    match = _FAN_SCRIPT.fullmatch(script)
    if match:
        return int(match[1] if match[1] is not None else match[2]) in _FAN_DUTIES
    return _RATIO_SCRIPT.fullmatch(script) is not None

def stock_script(key, percent):
    if key not in PROPERTIES or type(percent) is not int or not 0 <= percent <= 100:
        raise BackendError('Unsupported peripheral percentage')
    if key == 'led':
        return f'SET_PIN PIN=LED VALUE={percent / 100:.2f}'
    # Preserve the stock floating-point calculation and truncation order.
    value = 255 if percent == 100 else int(percent / 100.0 * 255.0)
    return f'M106 P{FAN_INDEX[key]} S{value} F1'

def native_k2_script(key, percent):
    """Current K2 Plus distribution profile; no dynamic object-name interpolation."""
    if key not in PROPERTIES or type(percent) is not int or not 0 <= percent <= 100:
        raise BackendError('Unsupported peripheral percentage')
    if key == 'modelFanPct':
        value = 255 if percent == 100 else int(percent / 100.0 * 255.0)
        return f'M106 S{value}'
    ratio = f'{percent / 100:.2f}'
    if key == 'caseFanPct':
        return ('SET_TEMPERATURE_FAN_MANUAL_SPEED '
                f'TEMPERATURE_FAN=chamber_exhaust_fans SPEED={ratio}')
    if key == 'auxiliaryFanPct':
        return f'SET_FAN_SPEED FAN=auxiliary_fan SPEED={ratio}'
    return f'SET_PIN PIN=chamber_led VALUE={ratio}'
