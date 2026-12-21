# nix eval --impure --file tests/nix/main-early-boot-delay.nix
let
  main = (import ./source-flake.nix {}).nixosConfigurations.hardware-main;
  inherit (main) config lib;
  initrd = config.boot.initrd.systemd;
  gate = "loom-early-boot-delay.service";
  guarded = name:
    let
      unit = initrd.units.${name};
      lines = lib.splitString "\n" unit.text;
    in
    unit.enable && unit.overrideStrategy == "asDropin"
    && builtins.elem "Requires=${gate}" lines
    && builtins.elem "After=${gate}" lines;
in
# Revisit the generator paths if the stage-1 disk inventory changes.
assert config.boot.initrd.enable && initrd.enable && initrd.root == "fstab";
assert config.boot.resumeDevice == "" && initrd.automounts == [];
assert initrd.managerEnvironment.SYSTEMD_SYSROOT_FSTAB.text == ''
  ${config.fileSystems."/".device} / ext4 x-initrd.mount 0 1
  ${config.fileSystems."/srv/loom".device} /srv/loom ext4 x-initrd.mount,defaults 0 2
'';
assert initrd.units.${gate}.enable;
assert lib.all (line: builtins.elem line (lib.splitString "\n" initrd.units.${gate}.text)) [
  "DefaultDependencies=false"
  "IgnoreOnIsolate=true"
  "Type=oneshot"
  "RemainAfterExit=true"
  "TimeoutStartSec=150s"
  "StandardOutput=journal+console"
];
assert lib.all guarded [
  "systemd-fsck-root.service"
  "systemd-fsck@.service"
  "sysroot.mount"
  "sysroot-srv-loom.mount"
  "systemd-hibernate-resume.service"
  "swap"
];
true
