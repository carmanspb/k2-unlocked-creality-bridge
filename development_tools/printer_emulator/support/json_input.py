"""Strict JSON input hooks for the emulator HTTP server."""


class ProtocolError(ValueError):
    pass

def _object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ProtocolError('Duplicate JSON key')
        result[key] = value
    return result

def _reject_constant(value):
    raise ProtocolError('Non-finite JSON number')
