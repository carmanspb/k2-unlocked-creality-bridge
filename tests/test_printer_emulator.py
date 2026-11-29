import unittest

from development_tools.printer_emulator.scenario import PrinterScenario
from development_tools.printer_emulator.support.errors import BackendError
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
