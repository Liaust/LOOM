{ lib, root }:

lib.fileset.toSource {
  inherit root;
  fileset = lib.fileset.unions [
    (root + "/go.mod")
    (root + "/go.sum")
    # Keep whole Go trees, including embedded files and hidden templates.
    (root + "/cmd")
    (root + "/internal")
    (root + "/tests/acceptance")
  ];
}
