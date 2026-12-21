path "loom-profile-secrets/data/profiles/{{identity.entity.id}}/+" {
  capabilities = ["create", "read"]
}

path "loom-profile-secrets/metadata/profiles/{{identity.entity.id}}/" {
  capabilities = ["list"]
}
