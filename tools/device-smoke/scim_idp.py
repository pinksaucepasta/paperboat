#!/usr/bin/env python3
"""A scripted SCIM identity provider for the F19 directory checks (PLAN F19-05/06).

Acts as the IdP of a WorkOS "Custom SCIM v2.0" directory: it creates users and groups and changes
them the way Okta or Entra ID do (group members are added with PATCH, users are suspended with
PATCH active=false). The directory endpoint and bearer token come from DIR/endpoint and DIR/token
(mode 0600, written without printing them); they are never printed.

Users alice and bob (@DOMAIN), groups eng (alice) and finance (bob). Commands:
  seed                 create the users and groups and add the group members
  user-add U GROUP     create user U if needed and add it to group GROUP
  group-remove U GROUP remove user U from group GROUP
  suspend|activate U   set user U inactive / active
  delete U             delete user U (404 when already gone)
  touch U              change U's family name (any change makes WorkOS send an event)
  users | groups       list them

Usage: scim_idp.py [--dir ~/test-scim] --domain sso-test.example.test COMMAND [USER]   (or PB_SCIM_DOMAIN)
"""
import argparse
import json
import os
import time
import urllib.error
import urllib.parse
import urllib.request

USERS = {'alice': 'Alice', 'bob': 'Bob'}
GROUPS = {'eng': ['alice'], 'finance': ['bob']}


class Directory:
    def __init__(self, path):
        self.endpoint = open(os.path.join(path, 'endpoint')).read().strip()
        self.token = open(os.path.join(path, 'token')).read().strip()

    def call(self, method, path, body=None):
        req = urllib.request.Request(self.endpoint + path, method=method,
                                     data=json.dumps(body).encode() if body is not None else None,
                                     headers={'Authorization': 'Bearer ' + self.token, 'Content-Type': 'application/scim+json'})
        try:
            with urllib.request.urlopen(req, timeout=30) as r:
                raw = r.read()
                return r.status, json.loads(raw) if raw else None
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode(errors='replace')[:300]

    def find(self, kind, attr, value):
        s, d = self.call('GET', '/%s?filter=%s' % (kind, urllib.parse.quote('%s eq "%s"' % (attr, value))))
        return (d.get('Resources') or [None])[0] if s == 200 else None

    def patch(self, kind, ident, op, path, value):
        return self.call('PATCH', '/%s/%s' % (kind, ident), {'schemas': ['urn:ietf:params:scim:api:messages:2.0:PatchOp'],
                                                            'Operations': [{'op': op, 'path': path, 'value': value}]})[0]


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument('--dir', default=os.path.expanduser('~/test-scim'))
    p.add_argument('--domain', default=os.environ.get('PB_SCIM_DOMAIN'), required='PB_SCIM_DOMAIN' not in os.environ, help='the test IdP domain, e.g. sso-test.example.test (or PB_SCIM_DOMAIN)')
    p.add_argument('command')
    p.add_argument('user', nargs='?')
    p.add_argument('group', nargs='?')
    a = p.parse_args()
    d = Directory(a.dir)
    email = lambda u: '%s@%s' % (u, a.domain)
    user = lambda u: d.find('Users', 'userName', email(u))

    def ensure_user(u, first='F19'):
        cur = user(u)
        if not cur:
            s, cur = d.call('POST', '/Users', {'schemas': ['urn:ietf:params:scim:schemas:core:2.0:User'], 'userName': email(u),
                'externalId': 'f19-' + u, 'name': {'givenName': first, 'familyName': 'F19'},
                'emails': [{'value': email(u), 'primary': True, 'type': 'work'}], 'active': True})
            print('user', u, s)
        return cur['id']

    def ensure_group(g):
        cur = d.find('Groups', 'displayName', g)
        if not cur:
            s, cur = d.call('POST', '/Groups', {'schemas': ['urn:ietf:params:scim:schemas:core:2.0:Group'], 'displayName': g, 'externalId': 'f19-' + g})
            print('group', g, s)
        return cur['id']

    if a.command == 'seed':
        ids = {u: ensure_user(u, first) for u, first in USERS.items()}
        for g, members in GROUPS.items():
            gid = ensure_group(g)
            # Like Okta: members are added with PATCH (WorkOS ignores members sent on create).
            print('members', g, d.patch('Groups', gid, 'add', 'members', [{'value': ids[m]} for m in members]))
    elif a.command == 'user-add':
        if not a.group:
            p.error('user-add needs a group')
        print('user-add', a.user, a.group,
              d.patch('Groups', ensure_group(a.group), 'add', 'members', [{'value': ensure_user(a.user)}]))
    elif a.command == 'group-remove':
        if not a.group:
            p.error('group-remove needs a group')
        cur, grp = user(a.user), d.find('Groups', 'displayName', a.group)
        if not cur or not grp:
            print('group-remove', a.user, a.group, 404)
        else:
            print('group-remove', a.user, a.group,
                  d.patch('Groups', grp['id'], 'remove', 'members', [{'value': cur['id']}]))
    elif a.command in ('suspend', 'activate'):
        print(a.command, a.user, d.patch('Users', user(a.user)['id'], 'replace', 'active', a.command == 'activate'))
    elif a.command == 'delete':
        cur = user(a.user)
        print('delete', a.user, d.call('DELETE', '/Users/' + cur['id'])[0] if cur else 404)
    elif a.command == 'touch':
        print('touch', a.user, d.patch('Users', user(a.user)['id'], 'replace', 'name.familyName', 'F19-%d' % time.time()))
    elif a.command in ('users', 'groups'):
        s, body = d.call('GET', '/' + a.command.capitalize())
        print(s, [(r.get('userName') or r.get('displayName'), r.get('active')) for r in (body or {}).get('Resources', [])] if s == 200 else body)
    else:
        p.error('unknown command')


if __name__ == '__main__':
    main()
