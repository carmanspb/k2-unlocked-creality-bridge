"""Save a cumulative profile without silently ending collection."""
from pathlib import Path


def save_running_profile(profiler,path):
    path=Path(path);temporary=path.with_suffix(path.suffix+'.tmp')
    try:
        # cProfile.dump_stats calls disable(), including on Python 3.14.
        profiler.dump_stats(str(temporary))
        temporary.replace(path)
    finally:
        profiler.enable()
