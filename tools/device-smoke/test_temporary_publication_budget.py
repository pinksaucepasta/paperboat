"""Temporary tunnel smoke waits for the bounded client and preserves publication failures."""
import subprocess
import unittest
from unittest.mock import patch

import temporary_manage


class TemporaryPublicationBudget(unittest.TestCase):
    def test_management_waits_for_client_publication_and_keeps_ttl_failure(self):
        leases = {}
        ended = set()
        calls = []

        def invoke(binary, *arguments, timeout=180, **kwargs):
            calls.append(arguments)
            if arguments[1] not in ('show', 'list', 'delete'):
                # A CLI publication completing after one minute is still inside
                # its existing two-minute bound. A 60s subprocess kills it.
                if timeout < 125:
                    raise subprocess.TimeoutExpired('pb tunnel', timeout)
                ttl = arguments[arguments.index('--ttl') + 1]
                if ttl == '60s':
                    raise RuntimeError('user TTL expired while publication was pending')
                identity = 'tunnel_fixture_' + str(len(leases))
                leases[identity] = {'schema': 'paperboat.tunnel/v1',
                                    'kind': 'tunnel', 'id': identity,
                                    'lease': {'state': 'ready'}, 'stable_endpoint': 'https://tunnel.example.test'}
                return dict(leases[identity])
            operation, identity = arguments[1:3]
            if operation == 'list':
                return {'items': [dict(leases[arguments[3]])]}
            if operation == 'delete':
                ended.add(identity)
            result = dict(leases[identity])
            if identity in ended:
                result['lease'] = {'state': 'stopped'}
            return {'tunnel': result, 'operation': None} if operation == 'delete' else result

        with patch.object(temporary_manage, 'invoke', side_effect=invoke), \
                patch.object(temporary_manage, 'registration', return_value={}), \
                patch('sys.argv', ['temporary_manage.py', 'fixture']):
            with self.assertRaisesRegex(RuntimeError, 'user TTL expired'):
                temporary_manage.main()
        self.assertEqual(set(leases), ended)
        self.assertEqual(2, len(ended))
        self.assertTrue(any(call[1] == 'delete' for call in calls))


if __name__ == '__main__':
    unittest.main()
