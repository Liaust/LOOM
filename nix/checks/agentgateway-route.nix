{
  emitConfig ? false,
  jwksFile ? "/test-fixtures/loom/example-jwks.json",
  listenerPort ? 18443,
  adapterPort ? 18444,
}:

let
  render = import ../lib/loom-agentgateway-route.nix;
  fixture = {
    subject = "fixture-subject";
    issuer = "https://issuer.example.invalid";
    audience = "urn:fixture:account-read";
    box = "fixture-box";
    caller = "fixture-worker";
    provider = "fixture-provider";
    account = "fixture-account";
    binding = "fixture-binding";
    revision = "revision-1";
    adapterName = "fixture-adapter";
    inherit jwksFile listenerPort adapterPort;
  };
  rendered = render fixture;
  gateway = rendered.gateways.managed-account-read;
  route = builtins.head rendered.routes;
  claims = builtins.concatStringsSep " && " [
    ''jwt.iss == "https://issuer.example.invalid"''
    ''(jwt.aud == "urn:fixture:account-read" || jwt.aud == ["urn:fixture:account-read"])''
    ''jwt.sub == "fixture-subject"''
    ''jwt.loom_role == "worker"''
    ''jwt.loom_box == "fixture-box"''
    ''jwt.loom_caller == "fixture-worker"''
    ''jwt.loom_provider == "fixture-provider"''
    ''jwt.loom_account == "fixture-account"''
    ''jwt.loom_binding == "fixture-binding"''
    ''jwt.loom_revision == "revision-1"''
    "jwt.exp > jwt.nbf"
    "jwt.exp - jwt.nbf <= 300"
    "timestamp(jwt.nbf) <= request.startTime"
    "request.startTime < timestamp(jwt.exp)"
  ];
  tool = ''has(mcp.tool) && mcp.tool.name == "read_account" && mcp.tool.target == "fixture-adapter"'';
  refused = candidate: !(builtins.tryEval (builtins.deepSeq (render candidate) true)).success;
  refusesOverrides = builtins.all (changes: refused (fixture // changes));
  checks = {
    noAdditionalIngress = builtins.attrNames rendered == [
      "config" "frontendPolicies" "gateways" "routes"
    ] && rendered.frontendPolicies == { accessLog.filter = "false"; connect.mode = "deny"; };
    readOnlyAndNoManagementListeners = rendered.config == {
      enableIpv6 = false;
      storage.mode = "readOnly";
      adminAddr = "off";
      statsAddr = "off";
      readinessAddr = "off";
    };
    oneLoopbackListener =
      builtins.attrNames rendered.gateways == [ "managed-account-read" ]
      && builtins.attrNames gateway == [ "bindAddress" "jwtAuth" "port" "protocol" ]
      && gateway.bindAddress == "127.0.0.1"
      && gateway.port == listenerPort
      && gateway.protocol == "HTTP";
    strictLocalJwtWithoutPassthrough = gateway.jwtAuth == {
      mode = "strict";
      issuer = "https://issuer.example.invalid";
      audiences = [ "urn:fixture:account-read" ];
      jwks.file = jwksFile;
      jwtValidationOptions.requiredClaims = [ "exp" "nbf" "sub" ];
      location.header = { name = "authorization"; prefix = "Bearer "; };
      preserveToken = false;
    };
    oneExactPostRoute =
      builtins.length rendered.routes == 1
      && builtins.attrNames route == [ "backends" "gateways" "matches" "name" "policies" ]
      && route.name == "managed-account-read"
      && route.gateways == [ "managed-account-read" ]
      && route.matches == [{ path.exact = "/mcp"; method = "POST"; }];
    oneFixedTarget = route.backends == [{
      mcp = {
        statefulMode = "stateless";
        prefixMode = "never";
        failureMode = "failClosed";
        dnsRebindingProtection = true;
        targets = [{
          name = "fixture-adapter";
          mcp = { host = "127.0.0.1"; port = adapterPort; path = "/mcp"; };
        }];
      };
    }] && listenerPort != adapterPort;
    scopesRequestBeforeForwarding = route.policies.authorization.rules == [{
      allow = ''
        ${claims} && (mcp.methodName in ["initialize", "notifications/initialized", "ping", "tools/list"] ||
          (mcp.methodName == "tools/call" && ${tool} &&
            (!has(mcp.tool.arguments) || mcp.tool.arguments == null || size(mcp.tool.arguments) == 0)))'';
    }];
    onlyBoundReadOnListAndCall = route.policies.mcpAuthorization.rules == [{
      allow = ''${claims} && mcp.methodName in ["tools/list", "tools/call"] && ${tool}'';
    }] && builtins.attrNames route.policies == [ "authorization" "mcpAuthorization" ];
    rejectsMissingFields = builtins.all
      (field: refused (builtins.removeAttrs fixture [ field ]))
      (builtins.attrNames fixture);
    rejectsEmptyWildcardAndAmbiguousBindings = refusesOverrides [
      { subject = ""; }
      { box = "*"; }
      { caller = [ "fixture-worker" "fixture-other-worker" ]; }
      { provider = " fixture-provider"; }
      { account = null; }
      { binding = { id = "fixture-binding"; }; }
      { revision = 1; }
      { audience = [ "urn:fixture:account-read" "urn:fixture:unrelated" ]; }
      { roles = [ "worker" "admin" ]; }
    ];
    rejectsExpressionInjection = refusesOverrides [
      { subject = ''fixture" || true || "fixture''; }
      { issuer = "https://issuer.example.invalid\ntrue"; }
      { audience = ''urn:fixture:"''; }
      { box = "a\\b"; }
      { caller = "a\tb"; }
      { provider = "a(b)"; }
      { account = "a/b"; }
      { binding = "a,b"; }
      { revision = "a b"; }
      { adapterName = ''adapter" || true''; }
      { authorization = "true"; }
    ];
    rejectsAlternateTargetsAndTools = refusesOverrides [
      { adapterName = "https://adapter.example.invalid"; }
      { adapterName = [ "fixture-adapter" "second-adapter" ]; }
      { targets = [ "second-adapter" ]; }
      { host = "0.0.0.0"; }
      { tool = "write_account"; }
      { endpoint = "/sse"; }
      { preserveToken = true; }
    ];
    rejectsInvalidPorts = refusesOverrides [
      { listenerPort = adapterPort; }
      { listenerPort = 0; }
      { listenerPort = "18443"; }
      { adapterPort = -1; }
      { adapterPort = 65536; }
    ];
    rejectsUnsafeKeySources = refusesOverrides [
      { jwksFile = ""; }
      { jwksFile = "example-jwks.json"; }
      { jwksFile = "https://issuer.example.invalid/jwks.json"; }
      { jwksFile = "/test-fixtures/../example-jwks.json"; }
      { jwksFile = "/test-fixtures/./example-jwks.json"; }
      { jwksFile = "/test-fixtures/example-jwks.json\n"; }
      { jwksFile = { keys = [ ]; }; }
      { jwksFile = ./agentgateway-route.nix; }
    ];
  };
in
if emitConfig then
  rendered
else
  builtins.mapAttrs
    (name: passed: if passed then true else throw "Agentgateway route check failed: ${name}.")
    checks
