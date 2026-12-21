{ config, lib, pkgs, ... }:

let
  # Absolute uptime, not another two minutes on each start or signal.
  delay = pkgs.writeCBin "loom-early-boot-delay" ''
    #include <errno.h>
    #include <stdio.h>
    #include <time.h>

    int main(void) {
      const struct timespec deadline = { .tv_sec = 120 };
      int rc;

      setbuf(stdout, NULL);
      printf("LOOM: holding disk recovery until %ld seconds of uptime\n", deadline.tv_sec);
      do {
        rc = clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, &deadline, NULL);
      } while (rc == EINTR);
      if (rc != 0) {
        errno = rc;
        perror("clock_nanosleep");
        return 1;
      }
      puts("LOOM: releasing disk recovery");
      return 0;
    }
  '';
in
{
  assertions = [
    {
      assertion = config.boot.initrd.enable && config.boot.initrd.systemd.enable
        && config.boot.initrd.systemd.root == "fstab"
        && !(lib.any (lib.hasPrefix "resume=") config.boot.kernelParams);
      message = "Main's disk recovery delay requires the systemd fstab initrd and no kernel resume device.";
    }
  ];

  boot.initrd.systemd = {
    storePaths = [ (lib.getExe delay) ];
    services.loom-early-boot-delay = {
      description = "Hold Main disk recovery until boot uptime reaches two minutes";
      unitConfig = {
        DefaultDependencies = false;
        # Isolating initrd-switch-root.target must not stop dependent mounts.
        IgnoreOnIsolate = true;
      };
      serviceConfig = {
        Type = "oneshot";
        ExecStart = lib.getExe delay;
        RemainAfterExit = true;
        TimeoutStartSec = "150s";
        StandardOutput = "journal+console";
      };
    };

    # Extend, never shadow, the fstab generator's root check and mounts.
    # Keep udev and .device jobs free to finish within their normal timeouts.
    units = lib.genAttrs [
      "systemd-fsck-root.service"
      "systemd-fsck@.service"
      "sysroot.mount"
      "sysroot-srv-loom.mount"
      "systemd-hibernate-resume.service"
      "swap" # swap.d covers any initrd swap; Main's fstab swap is stage 2.
    ] (_: {
      overrideStrategy = "asDropin";
      text = ''
        [Unit]
        Requires=loom-early-boot-delay.service
        After=loom-early-boot-delay.service
      '';
    });
  };
}
