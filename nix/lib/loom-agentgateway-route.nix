# Render one managed-account read for an adapter in the same private namespace.
inputs:

let
  matches = pattern: value:
    builtins.isString value
    && !builtins.hasContext value
    && builtins.match pattern value != null;
  identifier = matches "[A-Za-z0-9][A-Za-z0-9._-]{0,127}";
  tokenIdentifier = matches "[A-Za-z0-9][A-Za-z0-9._:/-]{0,255}";
  port = value: builtins.isInt value && value > 0 && value <= 65535;
  validators = {
    subject = identifier;
    issuer = tokenIdentifier;
    audience = tokenIdentifier;
    box = identifier;
    caller = identifier;
    provider = identifier;
    account = identifier;
    binding = identifier;
    revision = identifier;
    adapterName = matches "[a-z][a-z0-9-]{0,62}";
    listenerPort = port;
    adapterPort = port;
    jwksFile = value:
      matches "(/[A-Za-z0-9._-]+)+" value
      && builtins.match ".*/[.]{1,2}(/.*)?" value == null;
  };
  fields = builtins.attrNames validators;
  valid = field:
    validators.${field} inputs.${field}
    || throw "Invalid managed-account read route input: ${field}.";

  gatewayName = "managed-account-read";
  tool = "read_account";
  loopback = "127.0.0.1";
  endpoint = "/mcp";
  literal = builtins.toJSON;
  allOf = builtins.concatStringsSep " && ";
  audience = literal inputs.audience;
  callerBinding = allOf [
    "jwt.iss == ${literal inputs.issuer}"
    "(jwt.aud == ${audience} || jwt.aud == [${audience}])"
    "jwt.sub == ${literal inputs.subject}"
    ''jwt.loom_role == "worker"''
    "jwt.loom_box == ${literal inputs.box}"
    "jwt.loom_caller == ${literal inputs.caller}"
    "jwt.loom_provider == ${literal inputs.provider}"
    "jwt.loom_account == ${literal inputs.account}"
    "jwt.loom_binding == ${literal inputs.binding}"
    "jwt.loom_revision == ${literal inputs.revision}"
    # Use the gateway's request start timestamp to enforce both bounds without JWT clock leeway.
    "jwt.exp > jwt.nbf"
    "jwt.exp - jwt.nbf <= 300"
    "timestamp(jwt.nbf) <= request.startTime"
    "request.startTime < timestamp(jwt.exp)"
  ];
  toolBinding = allOf [
    "has(mcp.tool)"
    "mcp.tool.name == ${literal tool}"
    "mcp.tool.target == ${literal inputs.adapterName}"
  ];
  routeMethods = ''
    (mcp.methodName in ["initialize", "notifications/initialized", "ping", "tools/list"] ||
      (mcp.methodName == "tools/call" && ${toolBinding} &&
        (!has(mcp.tool.arguments) || mcp.tool.arguments == null || size(mcp.tool.arguments) == 0)))'';
in
assert builtins.isAttrs inputs && builtins.attrNames inputs == fields
  || throw "Managed-account read route requires exactly the declared input fields.";
assert builtins.all valid fields;
assert inputs.listenerPort != inputs.adapterPort
  || throw "Managed-account read route requires distinct listener and adapter ports.";
{
  config = {
    enableIpv6 = false;
    storage.mode = "readOnly";
    adminAddr = "off";
    statsAddr = "off";
    readinessAddr = "off";
  };

  frontendPolicies = {
    connect.mode = "deny";
    accessLog.filter = "false";
  };

  gateways.${gatewayName} = {
    bindAddress = loopback;
    port = inputs.listenerPort;
    protocol = "HTTP";
    jwtAuth = {
      mode = "strict";
      inherit (inputs) issuer;
      audiences = [ inputs.audience ];
      jwks.file = inputs.jwksFile;
      location.header = { name = "authorization"; prefix = "Bearer "; };
      preserveToken = false;
      jwtValidationOptions.requiredClaims = [ "exp" "nbf" "sub" ];
    };
  };

  routes = [
    {
      name = gatewayName;
      gateways = [ gatewayName ];
      matches = [{ path.exact = endpoint; method = "POST"; }];
      policies = {
        # Check the binding before contacting the target, including for initialization.
        authorization.rules = [{ allow = allOf [ callerBinding routeMethods ]; }];
        mcpAuthorization.rules = [{
          allow = allOf [
            callerBinding
            ''mcp.methodName in ["tools/list", "tools/call"]''
            toolBinding
          ];
        }];
      };
      backends = [{
        mcp = {
          statefulMode = "stateless";
          prefixMode = "never";
          failureMode = "failClosed";
          dnsRebindingProtection = true;
          targets = [{
            name = inputs.adapterName;
            mcp = { host = loopback; port = inputs.adapterPort; path = endpoint; };
          }];
        };
      }];
    }
  ];
}
