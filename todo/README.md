# Todo

Each file here is one sockeye change. The number gives the order in
which the changes land. The commit that finishes a change deletes its
file. The next file takes a number past the highest one ever used, so
a number in an old commit names one plan only.

No plan is open. The highest number used is 006.

Every change runs the `Checkfile` list before it opens.

## Security findings

Claude Security scans this repo. `claudesec show <id>` prints the
attack path and the fix criteria of a finding, so this file keeps no
copy. A plan names each finding that its change acts on.

A change that fixes a finding removes the ID from this index. After
the change lands, the owner runs `claudesec resolve`. A finding that
the threat model in `SECURITY.md` accepts gets
`--reason accepted_risk` and a note that names the attacker, the
consequence, and the boundary.

### Open findings

None.
