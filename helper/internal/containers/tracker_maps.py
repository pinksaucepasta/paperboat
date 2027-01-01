# Run by pbh inside the error tracker's container (manage.py shell): keeps the source maps of the versions that run, and only those.
# Input: a line of JSON, {"current": [versions], "add": version or ""}, and with "add" the zip of that version's maps after it.
import json
import os
import shutil
import sys
import tempfile
from datetime import timedelta

from django.core.files import File as Upload
from django.db.models import Exists, OuterRef, Q
from django.utils.timezone import now

from apps.files.assemble import AssembleTask, ChunkFileState, assemble_artifacts, get_assemble_status
from apps.files.models import File, FileBlob
from apps.organizations_ext.models import Organization
from apps.releases.models import Release
from apps.sourcecode.models import DebugSymbolBundle

wanted = json.loads(sys.stdin.buffer.readline())
organization = Organization.objects.get(slug="paperboat")
problem = ""
# After a restore the database names files that are not on this machine.
lost = [blob.pk for blob in FileBlob.objects.only("pk", "blob") if not blob.blob.storage.exists(blob.blob.name)]
FileBlob.objects.filter(pk__in=lost).delete()
if wanted["add"]:
    tempfile.tempdir = "/code/uploads/pbh"  # /tmp is small and counts as memory
    shutil.rmtree(tempfile.tempdir, ignore_errors=True)
    os.makedirs(tempfile.tempdir)
    with tempfile.NamedTemporaryFile() as file:
        shutil.copyfileobj(sys.stdin.buffer, file)
        file.flush()
        checksum = FileBlob.from_file(Upload(file, name="maps.zip")).checksum
        assemble_artifacts(organization, wanted["add"], checksum, [checksum])
    state, detail = get_assemble_status(AssembleTask.ARTIFACTS, organization.pk, checksum) or (None, None)
    if state == ChunkFileState.OK:  # marked as ours: the owner may upload maps of other programs
        Release.objects.filter(organization=organization, version=wanted["add"]).update(ref="pbh")
    else:
        problem = detail or "no answer"

ours = DebugSymbolBundle.objects.filter(organization=organization, release__ref="pbh")
current = ours.filter(release__version__in=wanted["current"])
# GlitchTip drops files after the days it keeps events (30), used or not: they are given again before.
fresh = current.filter(file__created__gte=now() - timedelta(days=20))
missing = sorted(set(wanted["current"]) - set(fresh.values_list("release__version", flat=True)))
if not missing:
    current.update(last_used=now())
    old = ours.exclude(release__version__in=wanted["current"])
    files = {pk for pair in old.values_list("file_id", "sourcemap_file_id") for pk in pair if pk}
    old.delete()
    used = DebugSymbolBundle.objects.filter(Q(file=OuterRef("pk")) | Q(sourcemap_file=OuterRef("pk")))
    File.objects.filter(pk__in=files).exclude(Exists(used)).delete()
print("maps " + json.dumps({"missing": missing, "problem": problem}))
