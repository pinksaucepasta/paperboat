import atexit
import os
import shutil
import tempfile

# A made-up machine list and lock folder: never the ones of a real run on this computer.
_scratch = tempfile.mkdtemp(prefix='e2e-selftest-')
atexit.register(shutil.rmtree, _scratch, ignore_errors=True)
os.environ['E2E_MACHINES'] = os.path.join(_scratch, 'machines.tsv')
os.environ['E2E_RUNS'] = os.path.join(_scratch, 'runs')
with open(os.environ['E2E_MACHINES'], 'w') as machines:
    machines.write(''.join(f'{name}-{number} {name}-{number} {platform}\n'
                           for name, platform in (('linux', 'linux'), ('mac', 'macos'), ('win', 'windows'))
                           for number in range(1, 4)))
