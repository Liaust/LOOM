{ config, lib, ... }:

let
  cfg = config.loom;
  serviceEnabled = (cfg.enable or false) && (cfg.service.enable or false);
  stateDir = "/var/lib/loom-activity-jobs";
in
{
  options.loom.jobActivity.enable = lib.mkEnableOption "job-only Activity recording in loomd";

  config = lib.mkIf cfg.jobActivity.enable {
    assertions = [
      {
        assertion = serviceEnabled;
        message = "Job-only Activity requires the LOOM daemon service.";
      }
      {
        assertion = !(cfg.service.activityObservation or false);
        message = "Job-only Activity cannot run with the combined LOOM Activity recorder.";
      }
    ];

    systemd = lib.mkIf serviceEnabled {
      services.loomd.environment = {
        LOOM_ACTIVITY_MODE = "job-only";
        LOOM_ACTIVITY_JOB_STATE_DIRECTORY = stateDir;
      };

      # Provision the optional directory independently of daemon startup.
      tmpfiles.rules = [ "d ${stateDir} 0700 ${cfg.user} ${cfg.group} - -" ];
    };
  };
}
