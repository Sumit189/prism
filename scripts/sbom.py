#!/usr/bin/env python3
"""CycloneDX 1.5 SBOM from `go version -m <binary>` on stdin. Usage: go version -m prism | sbom.py <version>"""
import json, sys, uuid, datetime

version = sys.argv[1] if len(sys.argv) > 1 else "dev"
go, comps = "", []
for line in sys.stdin:
    f = line.split()
    if not f:
        continue
    if f[0].endswith(":") and len(f) > 1 and f[1].startswith("go"):
        go = f[1]
    elif f[0] in ("dep", "=>") and len(f) >= 3 and f[2] != "(devel)":
        name, ver = f[1], f[2]
        c = {"type": "library", "name": name, "version": ver, "purl": f"pkg:golang/{name}@{ver}"}
        if f[0] == "=>" and comps:
            comps[-1] = c  # a replace directive: the replacement is what's built in
        else:
            comps.append(c)
if go:
    comps.append({"type": "library", "name": "stdlib", "version": go, "purl": f"pkg:golang/stdlib@{go.removeprefix('go')}"})
bom = {
    "bomFormat": "CycloneDX", "specVersion": "1.5", "serialNumber": f"urn:uuid:{uuid.uuid4()}", "version": 1,
    "metadata": {"timestamp": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                 "component": {"type": "application", "name": "prism", "version": version,
                               "licenses": [{"license": {"id": "BUSL-1.1"}}],
                               "supplier": {"name": "prism", "url": ["https://prismreview.dev"]}}},
    "components": comps,
}
json.dump(bom, sys.stdout, indent=2)
print()
