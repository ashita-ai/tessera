# Verify a release after the registry stops

The [missing orders example](../getting-started/missing-orders.md)
produces a signed check for a particular reader, producer build and
test report. Try changing one byte of the report without changing a
single test result. Which checks should still pass?

## Generate the evidence

Start in a Tessera source checkout with Go, Git, Node 22, Bash and jq.
Run the commands in the same Bash session. The driver shuts down both
HTTP services and the temporary registry before returning the directory.

```bash
make build
t="$PWD/bin/tessera"
proof=$(node scripts/last-page.mjs --evidence)
printf '%s\n' "$proof"
cd "$proof"
ls
```

| File | What it represents |
| --- | --- |
| `orders.mjs` and `orders.json` | The tested producer module and the submitted OpenAPI document |
| `fixed.xml` | Four passing JUnit cases from Billing |
| `receipt.json` | The registry's publication record, consumer decision and signed statement |
| `public.pem` | Billing's public verification key |
| `policy.json` | The requirements and selectors for this rollout |
| `pins.json` | The expected revisions, IDs and digests for the exercise |

The directory contains no signing key or server credentials.
**These files come from one exercise.** Someone able to replace the
whole directory could substitute the expected values too. In deployment,
obtain Billing's key from its owner, the policy digest from protected
configuration, the receipt digest from the publication job and running
versions from your deployment system. Preserve those records independently.

## Read the decision

```bash
jq '.document | {
  phase, decision,
  separate_teams: (.authenticated_by.team_id != .obligations[0].authenticated_by.team_id),
  billing: (.obligations[0] | {consumer, response, satisfied,
    operation: .requirements[0].operation,
    report_sha256: .attestations[0].statement.report_sha256})
}' receipt.json
```

Expect `phase: "published"`, `decision: "approved"` and two distinct team
IDs. Billing's response is `ready`. Orders separately confirmed publication.
Reading fields in a JSON file is useful for orientation. The next steps
check them against expectations.

## Check the names

Measure the module on disk and expand the required cases for both serving
versions. The policy contains two selectors. Each expands twice for the
one reader.

```bash
exercise_pin() { jq -er --arg key "$1" '.[$key]' pins.json; }
exercise_sha() {
  node -e 'console.log(require("node:crypto").createHash("sha256")
    .update(require("node:fs").readFileSync(process.argv[1])).digest("hex"))' "$1"
}
billing=$(exercise_pin consumer)
builds=(
  --commit "$(exercise_pin producer)"
  --serving-commit "$(exercise_pin serving)"
  --require-producer-artifact "api=sha256:$(exercise_sha orders.mjs)"
  --require-consumer-commit "$billing=$(exercise_pin reader)"
)
exercise_plan() {
  "$t" release plan policy.json --policy-sha256 "$(exercise_pin policy_sha256)" \
    "${builds[@]}" --report "$1" -f json
}
exercise_plan fixed.xml | jq '{status, required_cases, matched_cases}'
```

Expect `reports_match` and four of four cases. The plan checks test
identities and outcomes in the local XML. It cannot authenticate Billing.

## Check the signature and bytes

Use the selectors from the policy you just checked. For a real verification
job, read these inputs from an immutable snapshot.

```bash
exercise_verify() {
  "$t" release verify --file receipt.json \
    --contract "$(exercise_pin contract)" --sha256 "$(exercise_pin receipt_sha256)" \
    --from-contract "$(exercise_pin from_contract)" --spec orders.json \
    --trusted-key "$billing=public.pem" --report "$1" "${builds[@]}" \
    --junit-per-commit "$(jq -er '.checks[0].junit_per_commit[0]' policy.json)" \
    --junit-per-commit "$(jq -er '.checks[0].junit_per_commit[1]' policy.json)" \
    --require-authenticated --require-baseline --require-build-review \
    --require-producer-confirmation -f json
}
exercise_verify fixed.xml | jq '{verified, decision, checked_producer_artifacts}'
```

Expect `verified: true`. The receipt records what was approved at
publication. The offline check has no way to know about later decisions.

## Change one byte

Append a newline to a copy. Keep the original report intact.

```bash
{ cat fixed.xml; printf '\n'; } >edited.xml
exercise_sha fixed.xml
exercise_sha edited.xml
exercise_plan edited.xml | jq '{status, required_cases, matched_cases}'
exercise_verify edited.xml
```

The last command **should exit 1** with `missing trusted consumer check`.
The four case names and results still match, but Billing signed a different
report digest. Even harmless reformatting makes the report unverifiable.
Preserve the original bytes with the receipt.

A verified historical decision cannot authorize a new rollout. Use
[the live gate](release-gates.md#6-live-pre-deployment-gate-release-gate) with the
current policy, inventory and deployment baseline. This example has
already stopped the registry; see the
[five deployment checks](../getting-started/missing-orders.md#what-could-change-after-publication)
for why the same receipt that verifies here can still fail the live check
when Billing removes its condition.
Return to the checkout with `cd -` when finished.
