import asyncio
import json
import tempfile
import unittest
from pathlib import Path, PurePosixPath

from development_tools.printer_emulator.media import FixtureMediaServer, prepare_assets, preview_png
from development_tools.printer_emulator.recording import Recorder
from development_tools.printer_emulator.runtime import EmulatorServer
from development_tools.printer_emulator.scenario import PrinterScenario
from development_tools.printer_emulator.support.errors import BackendError
from development_tools.printer_emulator.support.status_query import CFS_FIELDS


class PrinterEmulatorTests(unittest.IsolatedAsyncioTestCase):
    def test_fast_print_spends_most_of_the_cycle_printing_with_faster_motion(self):
        fast = PrinterScenario(workload='fast-print')
        normal = PrinterScenario()
        self.assertGreater(dict(fast.stages)['printing'] / fast.cycle_seconds, 0.9)
        fast.advance(6)
        normal.advance(96)

        def travel(printer, next_time):
            before = printer.summary()['motion']['gcode_position']
            printer.advance(next_time)
            after = printer.summary()['motion']['gcode_position']
            self.assertEqual(printer.summary()['job']['state'], 'printing')
            return sum(abs(x - y) for x, y in zip(before[:2], after[:2]))

        self.assertGreater(travel(fast, 6.1), 5 * travel(normal, 96.1))
        fast.advance(fast.cycle_seconds)
        self.assertEqual(fast.summary()['job']['state'], 'standby')
        self.assertEqual(fast.summary()['progress'], 0)

    async def test_command_profiles_accept_only_their_own_fans_and_light(self):
        profiles = {
            'stock-k2': (
                ('M106 P0 S127 F1', 'M106 P1 S127 F1', 'M106 P2 S127 F1', 'SET_PIN PIN=LED VALUE=0.00'),
                {'output_pin fan0': 'value', 'output_pin fan1': 'value',
                 'output_pin fan2': 'value', 'output_pin LED': 'value'},
            ),
            'native-k2': (
                ('M106 S127', 'SET_TEMPERATURE_FAN_MANUAL_SPEED TEMPERATURE_FAN=chamber_exhaust_fans SPEED=0.50',
                 'SET_FAN_SPEED FAN=auxiliary_fan SPEED=0.50', 'SET_PIN PIN=chamber_led VALUE=0.00'),
                {'fan': 'speed', 'temperature_fan chamber_exhaust_fans': 'speed',
                 'fan_generic auxiliary_fan': 'speed', 'output_pin chamber_led': 'value'},
            ),
        }
        for profile, (commands, objects) in profiles.items():
            with self.subTest(profile=profile):
                printer = PrinterScenario(commands_profile=profile)
                for command in commands:
                    await printer.post('/printer/gcode/script', {'script': command})
                printer.advance(1)
                before = printer.summary()
                self.assertEqual(before['led'], 0)
                self.assertTrue(all(speed > 0 for speed in before['fans'].values()))
                other = next(name for name in profiles if name != profile)
                incompatible_commands, incompatible_objects = profiles[other]
                for command in incompatible_commands:
                    with self.assertRaises(BackendError):
                        await printer.post('/printer/gcode/script', {'script': command})
                self.assertEqual(printer.summary(), before)
                query = await printer.get('/printer/objects/query', objects | incompatible_objects)
                self.assertEqual(set(query['result']['status']), set(objects))

    async def test_manual_print_only_completes_after_resuming(self):
        printer = PrinterScenario(stage_seconds=1)
        await printer.post('/printer/print/start', {'filename': 'fixture_cube.gcode'})
        printer.advance(1)
        await printer.post('/printer/print/pause', {})
        before_pause = printer.summary()

        printer.advance(200)
        paused = printer.summary()
        self.assertEqual(paused['job']['state'], 'paused')
        self.assertEqual(paused['job']['print_duration'], before_pause['job']['print_duration'])
        self.assertEqual(paused['progress'], before_pause['progress'])
        self.assertEqual(paused['stage'], before_pause['stage'])

        await printer.post('/printer/print/resume', {})
        printer.advance(288)
        self.assertEqual(printer.summary()['job']['state'], 'printing')
        printer.advance(289)
        self.assertEqual(printer.summary()['job']['state'], 'complete')
        self.assertEqual(printer.summary()['progress'], 1.0)

    async def test_native_slot_inspection_holds_idle_without_interrupting_manual_print(self):
        printer = PrinterScenario(stage_seconds=1)
        printer.advance(2)
        self.assertEqual(printer.summary()['job']['state'], 'printing')

        request = {'api_version': 1, 'slot': 'external'}
        reply = printer.native_cfs_request('profile', request)
        self.assertEqual(reply['result']['profile']['material'], 'PLA')
        printer.advance(30)
        self.assertEqual(printer.summary()['job']['state'], 'standby')

        await printer.post('/printer/print/start', {'filename': 'fixture_cube.gcode'})
        printer.native_cfs_request('profile', request)
        self.assertEqual(printer.summary()['job']['state'], 'printing')

    async def test_external_spool_load_and_unload_update_native_status(self):
        for external_slot in ('R1A', 'T0A'):
            with self.subTest(slot=external_slot):
                printer = PrinterScenario()
                for feed, elapsed, expected_slot in ((1, 3, 4), (0, 6, -1)):
                    printer.application_action({
                        'action': 'feed',
                        'value': {'feed': feed, 'cId': external_slot, 'temperature': 210},
                    })
                    printer.advance(elapsed)
                    response = await printer.get('/printer/objects/query', {'box': CFS_FIELDS})
                    box = response['result']['status']['box']
                    self.assertEqual(box['loaded_slot'], expected_slot)
                    self.assertIs(box['slots'][4]['loaded'], bool(feed))
                    self.assertIs(printer.summary()['external_spool']['selected'], bool(feed))

    def test_invalid_feed_does_not_change_state_or_interrupt_advancement(self):
        printer = PrinterScenario(stage_seconds=1)
        valid = {'feed': 1, 'cId': 'T1A', 'temperature': 210}
        before = printer.summary()
        for value in (None, {}, dict(valid, cId=None), dict(valid, cId='T2A'),
                      dict(valid, feed=True), dict(valid, feed=2),
                      dict(valid, temperature=-1), dict(valid, temperature=351)):
            with self.subTest(value=value), self.assertRaises(BackendError):
                printer.application_action({'action': 'feed', 'value': value})
        self.assertIsNone(printer.filament_operation)
        self.assertEqual(printer.summary(), before)
        printer.advance(4)
        self.assertEqual(printer.summary()['stage'], 'printing_final')

    def test_invalid_print_mapping_leaves_options_unchanged(self):
        printer = PrinterScenario()
        with self.assertRaises(BackendError):
            printer.application_action({
                'action': 'print_options',
                'value': {'filamentsList': [{'cId': None}]},
            })
        self.assertEqual(printer.options, {})

    async def test_native_mapped_print_requires_all_inspected_tools(self):
        printer = PrinterScenario()
        filename = 'fixture_multicolor.gcode'
        script = '/printer/gcode/script'
        await printer.post(script, {'script': f'BOX_PRINT_INFO FILENAME="{filename}"'})
        query = CFS_FIELDS + ',runout_swap_enabled,print_mapping_version,print_info'
        response = await printer.get('/printer/objects/query', {'box': query})
        box = response['result']['status']['box']
        self.assertEqual(box['print_mapping_version'], 1)
        self.assertEqual(box['print_info']['filename'], filename)
        self.assertEqual([tool['tool'] for tool in box['print_info']['tools']], [0, 1])

        start = f'BOX_PRINT_START FILENAME="{filename}" MAP='
        for mapping in ('0:4', '0:4,0:1', '0:4,1:5'):
            with self.subTest(mapping=mapping), self.assertRaises(BackendError):
                await printer.post(script, {'script': start + mapping})
        self.assertFalse(printer.manual_print_active)

        await printer.post(script, {'script': start + '0:4,1:1'})
        self.assertTrue(printer.manual_print_active)
        self.assertEqual(printer.summary()['job']['filename'], filename)
        self.assertEqual(printer.summary()['job']['state'], 'printing')
        self.assertEqual(printer.loaded_override, 'R1A')

    async def test_moved_file_thumbnail_is_served_at_metadata_path(self):
        printer = PrinterScenario()
        image = preview_png()
        printer.media_assets = {'fixture_cube.png': ('image/png', image)}
        filename = 'sub/cube.gcode'
        await printer.post('/server/files/move', {
            'source': 'gcodes/fixture_cube.gcode', 'dest': f'gcodes/{filename}',
        })
        metadata = await printer.get('/server/files/metadata', {'filename': filename})
        thumbnail = metadata['result']['thumbnails'][0]['relative_path']
        route = PurePosixPath('gcodes') / PurePosixPath(filename).parent / thumbnail
        with tempfile.TemporaryDirectory() as directory:
            recorder = Recorder(Path(directory))
            media = FixtureMediaServer('http://127.0.0.1:17126', printer.media_assets, recorder)
            media.port = 0
            try:
                await media.start()
                port = media.server.sockets[0].getsockname()[1]
                reader, writer = await asyncio.open_connection('127.0.0.1', port)
                try:
                    writer.write(f'GET /{route} HTTP/1.1\r\nHost: localhost\r\n\r\n'.encode())
                    await writer.drain()
                    headers, body = (await reader.read()).split(b'\r\n\r\n', 1)
                    self.assertIn(b'200 OK', headers)
                    self.assertEqual(body, image)
                finally:
                    writer.close()
                    await writer.wait_closed()
            finally:
                await media.close()
                recorder.close()

    async def test_timelapse_media_download_and_ranges(self):
        clip = (Path(__file__).resolve().parents[1] / 'development_tools' / 'printer_emulator'
                / 'fixtures' / 'fixture_timelapse.mp4').read_bytes()
        with tempfile.TemporaryDirectory() as directory:
            recorder = Recorder(Path(directory))
            fixtures = Path(directory) / 'fixtures'
            assets = prepare_assets(fixtures)
            media = FixtureMediaServer('http://127.0.0.1:0', assets, recorder)
            try:
                await media.start()
                port = media.server.sockets[0].getsockname()[1]
                self.assertEqual(media.url, f"http://127.0.0.1:{port}")
                for method, byte_range, status, expected, content_range in (
                    ('GET', '', b'200 OK', clip, None),
                    ('HEAD', '', b'200 OK', b'', None),
                    ('GET', 'bytes=0-3', b'206 Partial Content', clip[:4], f'bytes 0-3/{len(clip)}'.encode()),
                    ('GET', 'bytes=-4', b'206 Partial Content', clip[-4:], f'bytes {len(clip)-4}-{len(clip)-1}/{len(clip)}'.encode()),
                    ('GET', f'bytes={len(clip)-5}-', b'206 Partial Content', clip[-5:],
                     f'bytes {len(clip)-5}-{len(clip)-1}/{len(clip)}'.encode()),
                    ('GET', f'bytes={len(clip)}-', b'416 Range Not Satisfiable', b'', f'bytes */{len(clip)}'.encode()),
                ):
                    with self.subTest(method=method, byte_range=byte_range):
                        reader, writer = await asyncio.open_connection('127.0.0.1', port)
                        try:
                            header = f'Range: {byte_range}\r\n' if byte_range else ''
                            writer.write((f'{method} /downloads/video/fixture_timelapse.mp4 HTTP/1.1\r\n'
                                          f'Host: localhost\r\n{header}\r\n').encode())
                            await writer.drain()
                            headers, body = (await reader.read()).split(b'\r\n\r\n', 1)
                            self.assertIn(status, headers.split(b'\r\n', 1)[0])
                            self.assertEqual(body, expected)
                            if method == 'HEAD':
                                self.assertIn(f'Content-Length: {len(clip)}'.encode(), headers)
                            if content_range:
                                self.assertIn(b'Content-Range: ' + content_range, headers)
                            if expected:
                                self.assertIn(b'Content-Type: video/mp4', headers)
                        finally:
                            writer.close()
                            await writer.wait_closed()
            finally:
                await media.close()
                recorder.close()

    async def test_native_cfs_api_profile_and_operations(self):
        printer = PrinterScenario()

        async def call(endpoint, **request):
            return (await printer.post(f'/printer/box/api/{endpoint}', {
                'request': dict(request, api_version=1),
            }))['result']

        profile = await call('profile', slot='external')
        edit = dict(slot='external', if_revision=profile['revision'], topology=profile['topology'],
                    changes={'brand': 'Fixture maker', 'name': 'Blue PLA', 'color': '3366FF'})
        changed = await call('profile', **edit)
        self.assertEqual(changed['profile']['brand'], 'Fixture maker')
        self.assertEqual((await call('profile', slot='external'))['profile']['name'], 'Blue PLA')
        with self.assertRaises(BackendError):
            await call('profile', **edit)

        info = await call('info')
        submit = dict(topology=info['topology'], request_id=info['next_request_id'])
        with self.assertRaises(BackendError):
            await call('submit', operation='load', slot='external', temperature=351, **submit)
        accepted = await call('submit', operation='load', slot='external', temperature=210, **submit)
        self.assertEqual(accepted['operation']['state'], 'accepted')
        query = {'box': CFS_FIELDS + ',runout_swap_enabled,operation'}
        printer.advance(1)
        status = (await printer.get('/printer/objects/query', query))['result']['status']
        self.assertEqual(status['box']['operation'], {'kind': 'load', 'state': 'running', 'progress': 0, 'temperature': 210})
        printer.advance(4)
        status = (await printer.get('/printer/objects/query', query))['result']['status']
        self.assertEqual(status['box']['operation'], {'kind': 'load', 'state': 'succeeded', 'progress': 100, 'temperature': 210})
        self.assertEqual(printer.loaded_override, 'R1A')
        with self.assertRaises(BackendError):
            await call('submit', operation='rfid_refresh', slot=1, **submit)
        info = await call('info')
        await call('submit', operation='rfid_refresh', slot=1, topology=info['topology'],
                   request_id=info['next_request_id'])
        self.assertIn('T1B', printer.rfid_deadlines)

    async def test_gcode_upload_is_visible_and_can_start(self):
        printer = PrinterScenario()
        gcode = (b'G28\n; filament used [mm] = 100, 0, 12.5\n'
                 b'; filament_colour = #FF0000;#00FF00;#0000FF\n; filament_type = PLA;PETG;ABS\n')
        payload = (
            b'--fixture\r\nContent-Disposition: form-data; name="root"\r\n\r\ngcodes\r\n'
            b'--fixture\r\nContent-Disposition: form-data; name="file"; filename="cloud-part.gcode"\r\n'
            b'Content-Type: application/octet-stream\r\n\r\n' + gcode + b'\r\n--fixture--\r\n'
        )
        with tempfile.TemporaryDirectory() as directory:
            recorder = Recorder(Path(directory))
            server = EmulatorServer(printer, recorder, port=0, profile_enabled=False)
            try:
                port = await server.start()
                for expected in (b'200', b'400'):
                    reader, writer = await asyncio.open_connection('127.0.0.1', port)
                    try:
                        writer.write((f'POST /server/files/upload HTTP/1.1\r\nHost: localhost\r\n'
                                      f'Content-Type: multipart/form-data; boundary=fixture\r\n'
                                      f'Content-Length: {len(payload)}\r\n\r\n').encode() + payload)
                        await writer.drain()
                        headers, body = (await reader.read()).split(b'\r\n\r\n', 1)
                        self.assertEqual(headers.split()[1], expected)
                        if expected == b'200':
                            self.assertEqual(json.loads(body)['item'],
                                             {'path': 'cloud-part.gcode', 'root': 'gcodes'})
                    finally:
                        writer.close()
                        await writer.wait_closed()
                metadata = await printer.get('/server/files/metadata', {'filename': 'cloud-part.gcode'})
                self.assertEqual(metadata['result']['size'], len(gcode))
                self.assertEqual(metadata['result']['thumbnails'], [])
                await printer.post('/printer/gcode/script', {'script': 'BOX_PRINT_INFO FILENAME="cloud-part.gcode"'})
                status = await printer.get('/printer/objects/query', {
                    'box': CFS_FIELDS + ',runout_swap_enabled,print_mapping_version,print_info',
                })
                tools = status['result']['status']['box']['print_info']['tools']
                self.assertEqual(tools, [
                    {'tool': 0, 'color': '#FF0000', 'material': 'PLA'},
                    {'tool': 2, 'color': '#0000FF', 'material': 'ABS'},
                ])
                await printer.post('/printer/gcode/script', {
                    'script': 'BOX_PRINT_START FILENAME="cloud-part.gcode" MAP=0:4,2:1',
                })
                self.assertEqual(printer.summary()['job']['filename'], 'cloud-part.gcode')
            finally:
                await server.close()
                recorder.close()
