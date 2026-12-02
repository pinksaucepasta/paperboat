#!/usr/bin/env python3
"""G-57 setup, run on the controller by smoke_g31k.run_local (cwd tools/device-smoke, the row's pb client): the team's first
recording, started in the console (the only place a recording starts and the place the team key is made), then stopped.
Prints {"check": "first-recording-key", "status": "PASS"|"FAIL", "generation": N}; the key must be generation 1.
Usage: first_recording_key.py TARGET --team TEAM --vault-password-file FILE --console-start-cmd CMD"""
import argparse
import json
import os
import sys

sys.path.insert(0, os.getcwd())  # tools/device-smoke: the smoke's own helpers, unchanged
import recordings_key_rotation as rk  # noqa: E402
import recordings_lifecycle as rec  # noqa: E402


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    parser.add_argument('--team', required=True)
    parser.add_argument('--vault-password-file')
    parser.add_argument('--console-start-cmd', required=True)
    args = parser.parse_args()
    os.environ['PB_SMOKE_WORKSPACE'] = args.team
    rec.unlock(args.vault_password_file)
    receipt = {'check': 'first-recording-key', 'status': 'FAIL'}
    name = 'smoke-key-' + os.urandom(5).hex()
    session = rec.Session(args.target, name)
    try:
        sid = session.session_id()
        real, control = rk.console_start(args.team, args.console_start_cmd)
        control('start', sid)
        rec.wait_for('REC in this client', session.saw_rec, timeout=60, interval=0.3)
        real('stop', sid)
        receipt['generation'] = rk.key_generation(args.team)
        receipt['status'] = 'PASS' if receipt['generation'] == 1 else 'FAIL'
    except Exception as error:  # noqa: BLE001 one receipt line, the wrapper fails the setup with it
        receipt['error'] = str(error)[:300]
    finally:
        session.end()
        rec.cleanup(rec.PB, args.target, name)
    print(json.dumps(receipt), flush=True)
    sys.exit(0 if receipt['status'] == 'PASS' else 1)


if __name__ == '__main__':
    main()
