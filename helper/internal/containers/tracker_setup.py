# Run by pbh inside the error tracker's container (manage.py shell), at every start: it changes only what differs.
import json
import sys
from uuid import UUID

from allauth.account.models import EmailAddress
from django.core.cache import cache
from django.db import connection, transaction

from apps.api_tokens.models import APIToken
from apps.event_ingest.constants import EVENT_BLOCK_CACHE_KEY
from apps.organizations_ext.models import Organization
from apps.projects.models import Project, ProjectKey
from apps.teams.models import Team
from apps.users.models import User

wanted = json.load(sys.stdin)
with transaction.atomic():
    organization, _ = Organization.objects.get_or_create(slug="paperboat", defaults={"name": "Paperboat"})
    user = User.objects.filter(is_superuser=True).order_by("pk").first()
    if user is None:  # without a password: the owner chooses it with the link of "pbh admin link"
        user = User.objects.create_superuser(wanted["email"], None)
        EmailAddress.objects.create(user=user, email=user.email, primary=True, verified=True)
    if not organization.users.filter(pk=user.pk).exists():
        organization.add_user(user)
    team, _ = Team.objects.get_or_create(slug="paperboat", organization=organization)
    team.members.add(organization.organization_users.get(user=user))
    for number, name in enumerate(wanted["order"], 1):
        project = Project.objects.filter(pk=number).first()
        if project is None:
            project = Project(pk=number, name=name, organization=organization)
            project.save(force_insert=True)
            team.projects.add(project)
        ProjectKey.objects.update_or_create(project=project, name="pbh", defaults={"public_key": UUID(wanted["keys"][name]), "is_active": True})
    with connection.cursor() as cursor:  # projects the owner adds are numbered after ours
        cursor.execute("select setval(pg_get_serial_sequence('projects_project', 'id'), (select max(id) from projects_project))")
    token = APIToken.objects.filter(label="pbh").first() or APIToken.objects.create(user=user, label="pbh")
    if token.token != wanted["token"]:
        APIToken.objects.filter(pk=token.pk).update(token=wanted["token"])
        token.refresh_from_db()
    token.add_permissions(["org:read", "project:read", "event:read"])
# A key that sent something before it was made is refused for 30 seconds.
cache.delete_many([f"{EVENT_BLOCK_CACHE_KEY}{number}:{UUID(wanted['keys'][name])}" for number, name in enumerate(wanted["order"], 1)])
print("tracker is set up")
