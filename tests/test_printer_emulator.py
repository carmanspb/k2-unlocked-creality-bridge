import unittest

from development_tools.printer_emulator.scenario import PrinterScenario
from development_tools.printer_emulator.support.status_query import CFS_FIELDS


class PrinterEmulatorTests(unittest.IsolatedAsyncioTestCase):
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
