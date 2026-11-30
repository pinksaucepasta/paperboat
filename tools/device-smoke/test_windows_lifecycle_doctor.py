import json
import unittest

import pairing_lifecycle
import windows_lifecycle


def report(overall, *checks):
    return json.dumps({'overall': overall, 'checks': [{'code': code, 'status': status, 'summary': summary} for code, status, summary in checks]})


def busy(text=pairing_lifecycle.HTTP_SYS_PORT_WARNING):
    return ('daemon:browser_urls_unavailable', 'warning', text + '.')


class DoctorOkTest(unittest.TestCase):
    def test_healthy(self):
        self.assertTrue(windows_lifecycle.doctor_ok(report('healthy')))
        self.assertFalse(windows_lifecycle.doctor_ok('pb: could not finish'))

    def test_only_the_runner_http_sys_warning_is_tolerated(self):
        self.assertTrue(windows_lifecycle.doctor_ok(report('degraded', busy())))
        self.assertFalse(windows_lifecycle.doctor_ok(report('degraded', busy('another program owns port 80'))))
        self.assertFalse(windows_lifecycle.doctor_ok(report('degraded', busy(), ('udp_ipv4', 'fail', 'blocked'))))
        self.assertFalse(windows_lifecycle.doctor_ok(report('unhealthy', busy())))

    def test_the_http_only_busy_port_warning_is_tolerated(self):
        http_only = busy(pairing_lifecycle.HTTP_SYS_HTTP_PORT_WARNING)
        self.assertTrue(windows_lifecycle.doctor_ok(report('degraded', http_only)))
        self.assertFalse(windows_lifecycle.doctor_ok(report('degraded', http_only, ('udp_ipv4', 'fail', 'blocked'))))


if __name__ == '__main__':
    unittest.main()
