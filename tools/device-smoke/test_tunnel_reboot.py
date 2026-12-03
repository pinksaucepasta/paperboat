import unittest
from types import SimpleNamespace

import tunnel_reboot


class VmStates(unittest.TestCase):
    def test_a_host_without_hyperv_has_no_vms(self):
        device = SimpleNamespace(ps=lambda step, script, timeout: (0, '\r\n'))
        self.assertEqual(tunnel_reboot.vm_states(device), [])

    def test_the_vm_query_guards_get_vm_and_always_yields_a_list(self):
        self.assertIn('Get-Command Get-VM', tunnel_reboot.VM_STATE)
        self.assertIn('-InputObject @(', tunnel_reboot.VM_STATE)

    def test_vms_are_parsed(self):
        device = SimpleNamespace(ps=lambda step, script, timeout: (0, '[{"Name":"a","State":"Running","AutoStart":"Nothing"}]'))
        self.assertEqual(tunnel_reboot.vm_states(device)[0]['Name'], 'a')


if __name__ == '__main__':
    unittest.main()
