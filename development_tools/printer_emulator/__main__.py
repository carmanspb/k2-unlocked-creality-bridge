"""Run the looping synthetic printer backend. Never connects to a printer/cloud."""
import argparse
import asyncio
import cProfile
import json
from pathlib import Path
import signal
import tempfile

from .scenario import PrinterScenario
from .recording import Recorder
from .runtime import EmulatorServer
from ..profiling import save_running_profile


async def run(args):
    args.log_directory.mkdir(parents=True,exist_ok=True,mode=0o700)
    directory=args.log_directory if args.reuse_log_directory else Path(tempfile.mkdtemp(prefix='session-',dir=args.log_directory))
    recorder=Recorder(directory)
    config=json.loads(args.config.read_text()) if args.config else {}
    settings=config.get('printer_settings')
    commands_profile = args.commands_profile or config.get('commands_profile', 'stock-k2')
    workload = args.workload or config.get('workload', 'normal')
    tick = args.tick_seconds if args.tick_seconds is not None else (0.1 if workload == 'fast-print' else 1.0)
    model = PrinterScenario(stage_seconds=args.stage_seconds, cfs_schema=args.cfs_schema,
                            printer_settings=settings, commands_profile=commands_profile, workload=workload)
    media=None
    from .media import FixtureMediaServer, prepare_assets
    assets = await asyncio.to_thread(prepare_assets, directory / 'fixtures')
    model.media_assets = assets
    if config.get('media_base_url'):
        media=FixtureMediaServer(config['media_base_url'],assets,recorder)
    server=EmulatorServer(model,recorder,args.host,args.port,tick=tick,
                          profile_interval=args.profile_interval,profile_enabled=config.get('performance_metrics',True))
    stopped=asyncio.Event();loop=asyncio.get_running_loop()
    for sig in (signal.SIGINT,signal.SIGTERM):loop.add_signal_handler(sig,stopped.set)
    profiler=cProfile.Profile() if args.cpu_profile else None
    if profiler:profiler.enable()
    try:
        if media:
            await media.start()
            model.media_base_url = media.url
        port=await server.start()
        url_host=f'[{server.host}]' if ':' in server.host else server.host
        metadata=dict(synthetic=True,moonraker_url=f'http://{url_host}:{port}',
            log_directory=str(directory.resolve()),stages=model.stages,
            cycle_seconds=model.cycle_seconds,profile_interval=args.profile_interval,
            cfs_schema=args.cfs_schema,commands_profile=commands_profile,workload=workload,tick_seconds=tick,cloud_connected=False)
        if media:
            metadata['media_base_url'] = media.url
        (directory/'run.json').write_text(json.dumps(metadata,indent=2)+'\n')
        print(json.dumps(metadata),flush=True)
        deadline=None if not args.duration else loop.time()+args.duration
        while not stopped.is_set():
            remaining=None if deadline is None else deadline-loop.time()
            if remaining is not None and remaining<=0:break
            try:await asyncio.wait_for(stopped.wait(),min(args.profile_interval,remaining) if remaining else args.profile_interval)
            except TimeoutError:pass
            if profiler:save_running_profile(profiler,directory/'cpu.prof')
    finally:
        if media:await media.close()
        await server.close()
        if server.profile_enabled and server.last_profile:server.profile()
        if profiler:
            profiler.disable();profiler.dump_stats(str(directory/'cpu.prof'))
        recorder.close()
        for sig in (signal.SIGINT,signal.SIGTERM):loop.remove_signal_handler(sig)


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--config',type=Path,help='Emulator JSON configuration')
    parser.add_argument('--host',default='127.0.0.1')
    parser.add_argument('--port',type=int,default=17127)
    parser.add_argument('--stage-seconds',type=int,help='Override every stage, 1..120 seconds')
    parser.add_argument('--workload', choices=('normal', 'fast-print'), help='Synthetic print workload (default: normal)')
    parser.add_argument('--tick-seconds', type=float, help='Override the workload update interval')
    parser.add_argument('--profile-interval',type=float,default=10.)
    parser.add_argument('--duration',type=float,default=0,help='Stop after N seconds; 0 runs until Ctrl+C')
    parser.add_argument('--commands-profile',choices=('stock-k2','native-k2'),
                        help='Fan and light command set (default: stock-k2)')
    parser.add_argument('--cfs-schema',choices=('native-v1','stock-t1'),default='native-v1')
    parser.add_argument('--cpu-profile',action='store_true',help='Continuously update cumulative cpu.prof')
    parser.add_argument('--log-directory',type=Path,default=Path('local-reports/printer-emulator'))
    parser.add_argument('--reuse-log-directory',action='store_true',help='Rotate logs in one directory across restarts')
    args=parser.parse_args()
    if args.duration<0 or not args.duration<float('inf'):parser.error('Expected a finite nonnegative duration')
    try:asyncio.run(run(args))
    except (OSError,ValueError) as error:parser.exit(1,f'Emulator failed: {type(error).__name__}\n')


if __name__=='__main__':main()
