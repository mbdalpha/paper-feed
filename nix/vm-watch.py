"""Reads the catalog from one server over and over until STOP_FILE exists, for the NixOS VM test.

Every index request must succeed. While the index holds still from before the day files are read
to after, every day file must match its listed sha256. The last line of LOG_FILE counts the reads
and the problems.
"""

import hashlib
import json
import os
import ssl
import sys
import urllib.request

BASE, LOG_FILE, STOP_FILE = sys.argv[1:4]
# The VM's certificate is a self-signed placeholder.
CONTEXT = ssl._create_unverified_context()


def get(path):
    with urllib.request.urlopen(BASE + path, context=CONTEXT, timeout=5) as reply:
        return reply.read()


reads = problems = 0
with open(LOG_FILE, "w") as log:
    while not os.path.exists(STOP_FILE):
        try:
            before = get("/v1/index.json")
            wrong = []
            for topic in json.loads(before)["topics"]:
                for day in topic["days"]:
                    try:
                        body = get("/v1/" + day["path"])
                    except Exception as e:
                        wrong.append(f"{day['path']}: {e}")
                        continue
                    if hashlib.sha256(body).hexdigest() != day["sha256"]:
                        wrong.append(f"{day['path']}: sha256 differs")
            after = get("/v1/index.json")
        except Exception as e:
            problems += 1
            log.write(f"index: {e}\n")
            continue
        reads += 1
        if before == after and wrong:
            problems += 1
            log.write("\n".join(wrong) + "\n")
    log.write(f"reads={reads} problems={problems}\n")
