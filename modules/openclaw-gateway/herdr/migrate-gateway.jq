# Apply once to a copy of the stopped Personal gateway's config.
def interactive_tools: ["read", "write", "edit", "session_status"];
def goal_tools: ["get_goal", "create_goal", "update_goal"];
def research_tools: interactive_tools + goal_tools + ["web_search", "web_fetch"];
def token_provider: {source: "file", mode: "singleValue", path: "/var/lib/loom-oc-herdr/gateway"};
def token_ref: {source: "file", provider: "personal-gateway", id: "value"};

if type != "object" then error("Expected a Personal gateway config object") else . end
| (.tools.allow == (research_tools + ["loom_project", "loom_skills"]) or
   (.tools.allow == interactive_tools and .tools.fs.workspaceOnly == true)) as $legacyWorkspaceTools
| ($legacyWorkspaceTools or .tools.allow == (research_tools + ["exec"]) or
   .tools.allow == (interactive_tools + goal_tools + ["exec"])) as $legacyTools
| if .gateway.auth.mode == "token" and .gateway.auth.token == null then
    if .secrets.providers."personal-gateway" != null and .secrets.providers."personal-gateway" != token_provider then
      error("Review the existing personal-gateway SecretRef provider")
    else
      .secrets.providers."personal-gateway" = token_provider
      | .gateway.auth.token = token_ref
    end
  else . end
| if (.plugins.allow | type) == "array" then
    .plugins.allow |= map(select(. != "loom-resources"))
  else . end
| if (.plugins.load.paths | type) == "array" then
    .plugins.load.paths |= map(select(. != "/etc/loom-herdr/resources"))
  else . end
| del(.plugins.entries["loom-resources"])
| if $legacyTools then
    del(.tools.allow)
    | if .tools.deny == ["apply_patch"] then del(.tools.deny) else . end
  elif (.tools.allow | type) == "array" then
    .tools.allow |= map(select(. != "loom_project" and . != "loom_skills"))
  else . end
| if $legacyWorkspaceTools and .tools.fs.workspaceOnly == true then
    del(.tools.fs.workspaceOnly) | if .tools.fs == {} then del(.tools.fs) else . end
  else . end
| .skills.load.extraDirs //= []
| if (.skills.load.extraDirs | index("/etc/loom-herdr/skills")) == null then
    .skills.load.extraDirs += ["/etc/loom-herdr/skills"]
  else . end
