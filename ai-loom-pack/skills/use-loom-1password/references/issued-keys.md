# Save an issued key without displaying it

Use only after checking that the key may be shared with all enabled agents.
Select the exact Managed vault ID and a unique non-secret title. Use an
already authorized producer that emits one JSON object with a `key` string.
Do not run the producer separately or paste the key into a prompt.

```bash
set +x
set -euo pipefail
item=$(trusted-producer --json |
  jq -ecs --arg title "$title" '
    if length != 1 or (.[0].key | type) != "string" or (.[0].key | length) == 0
    then error("expected one key")
    else {title:$title,category:"API_CREDENTIAL",
          fields:[{id:"credential",label:"credential",type:"CONCEALED",value:.[0].key}]}
    end' 2>/dev/null |
  op item create --vault "$managed" --format=json - | jq -er '.id')
SERVICE_TOKEN="op://$managed/$item/credential" op run -- service-client status
```

Replace the example commands and variable with the approved producer and
consumer. Keep error output free of values. On an uncertain creation result,
look up the title before repeating any issuance. For existing entries preserve
the item ID and other fields. Do not generate a second key as a test.
[Native item templates](https://www.1password.dev/cli/item-create).
