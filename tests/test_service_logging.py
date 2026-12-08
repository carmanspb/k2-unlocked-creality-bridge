"""Verify the packaged OpenRC service uses bounded system logging."""

from pathlib import Path
import subprocess
import unittest


class ServiceLoggingTests(unittest.TestCase):
    def test_service_routes_both_streams_to_syslog(self):
        script = Path(__file__).resolve().parents[1] / "packaging/k2-creality-bridge.init"
        subprocess.run(["sh", "-n", script], check=True)
        content = script.read_text()
        self.assertIn('output_logger="/usr/bin/logger -t k2-creality-bridge"', content)
        self.assertIn('error_logger="$output_logger"', content)
        self.assertIn("need localmount k2-application-settings syslog", content)
        self.assertIn('supervisor="supervise-daemon"', content)
        self.assertIn('umask="0077"', content)
        self.assertNotIn("output_log=", content)
        self.assertNotIn("error_log=", content)
        self.assertNotIn("bridge_logs", content)
