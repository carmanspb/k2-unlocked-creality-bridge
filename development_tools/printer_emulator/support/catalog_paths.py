"""Validation of synthetic printer paths and thumbnail references."""

from pathlib import PurePosixPath

from .errors import BackendError


def relative_path(value):
    if not isinstance(value, str) or not value or '\\' in value:
        raise BackendError('Invalid catalog path')
    try:
        size = len(value.encode('utf-8'))
    except UnicodeError:
        raise BackendError('Invalid catalog path') from None
    if (size > 1024 or value.startswith('/')
            or any(part in ('', '.', '..') for part in value.split('/'))
            or any(ord(c) < 32 or ord(c) == 127 for c in value)):
        raise BackendError('Invalid catalog path')
    return value


STOCK_THUMBNAIL_ROOT='/mnt/UDISK/creality/local_gcode/original'

def stock_thumbnail_path(path):
    """Stock pFileList namespace; the media adapter owns the byte mapping."""
    return STOCK_THUMBNAIL_ROOT+'/'+str(PurePosixPath(relative_path(path)).with_suffix('.png'))
