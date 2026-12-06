{
  config,
  options,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.paperfeed;
  toml = pkgs.formats.toml { };
  stateDir = "/var/lib/paperfeed";
  publicDir = "${stateDir}/public";
  catalogSocket = "/run/paperfeed-catalog.sock";

  # check-config reads no key file, so a broken config fails the system build, not the timer.
  configFile =
    let
      raw = toml.generate "paperfeed.toml" cfg.settings;
    in
    pkgs.runCommand "paperfeed.toml" { } ''
      ${lib.getExe cfg.package} check-config --config ${raw} > /dev/null
      cp ${raw} $out
    '';

  servePort = lib.toInt (lib.last (lib.splitString ":" cfg.serve.listen));

  hasExplicitServingOptions = lib.any (option: option.highestPrio < (lib.mkOptionDefault null).priority) [
    options.services.paperfeed.serve.enable
    options.services.paperfeed.nginx.enable
  ];

  hardening = {
    User = "paperfeed";
    Group = "paperfeed";
    UMask = "0022";
    CapabilityBoundingSet = "";
    AmbientCapabilities = "";
    NoNewPrivileges = true;
    PrivateTmp = true;
    PrivateDevices = true;
    PrivateUsers = true;
    DevicePolicy = "closed";
    ProtectSystem = "strict";
    ProtectHome = true;
    ProtectProc = "invisible";
    ProcSubset = "pid";
    ProtectClock = true;
    ProtectHostname = true;
    ProtectKernelLogs = true;
    ProtectKernelModules = true;
    ProtectKernelTunables = true;
    ProtectControlGroups = true;
    RestrictAddressFamilies = [
      "AF_INET"
      "AF_INET6"
      "AF_UNIX"
    ];
    RestrictNamespaces = true;
    RestrictRealtime = true;
    RestrictSUIDSGID = true;
    RemoveIPC = true;
    LockPersonality = true;
    MemoryDenyWriteExecute = true;
    SystemCallArchitectures = "native";
    SystemCallFilter = [
      "@system-service"
      "~@privileged"
    ];
    SystemCallErrorNumber = "EPERM";
  };
in
{
  options.services.paperfeed = {
    enable = lib.mkEnableOption "Paper Feed, which collects papers for configured topics, rates them with an LLM and publishes a static catalog";

    package = lib.mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.callPackage ./nix/package.nix { }";
      description = "The paperfeed package.";
    };

    settings = lib.mkOption {
      default = { };
      description = ''
        The paperfeed config, rendered to TOML. See server/example-config.toml for every key.
        `server.state_dir`, `server.public_dir` and `server.listen` are set by this module.

        Never put a key here: this file lands in the world-readable Nix store. Give each provider
        `api_key_file = "$CREDENTIALS_DIRECTORY/<name>"` and load the file through
        {option}`services.paperfeed.credentials`.
      '';
      example = lib.literalExpression ''
        {
          default_provider = "morph";
          providers.morph = {
            type = "openai";
            base_url = "https://api.morphllm.com/v1";
            model = "morph-dsv41flash";
            api_key_file = "$CREDENTIALS_DIRECTORY/morph";
          };
          topics = [
            {
              id = "ai-safety";
              name = "AI safety";
              description = "Alignment, interpretability, evaluations and red-teaming of AI systems.";
              sources = [ { type = "arxiv"; categories = [ "cs.LG" "cs.CL" "cs.AI" ]; } ];
            }
          ];
        }
      '';
      type = lib.types.submodule {
        freeformType = toml.type;
        options.server = lib.mkOption {
          default = { };
          description = "The `[server]` table.";
          type = lib.types.submodule {
            freeformType = toml.type;
            options = {
              state_dir = lib.mkOption {
                type = lib.types.str;
                default = stateDir;
                readOnly = true;
                description = "Where refresh keeps its state. The module's StateDirectory.";
              };
              public_dir = lib.mkOption {
                type = lib.types.str;
                default = publicDir;
                readOnly = true;
                description = "The published catalog, which nginx and `paperfeed serve` read.";
              };
              listen = lib.mkOption {
                type = lib.types.str;
                default = cfg.serve.listen;
                defaultText = lib.literalExpression "config.services.paperfeed.serve.listen";
                readOnly = true;
                description = "Set through {option}`services.paperfeed.serve.listen`.";
              };
            };
          };
        };
      };
    };

    credentials = lib.mkOption {
      type = lib.types.attrsOf (
        lib.types.pathWith {
          inStore = false;
          absolute = true;
        }
      );
      default = { };
      example = {
        morph = "/run/agenix/morph";
        openalex = "/run/secrets/openalex";
      };
      description = ''
        Key files by name, loaded with systemd's `LoadCredential=`. paperfeed reads each one as
        `$CREDENTIALS_DIRECTORY/<name>`, so a provider or OpenAlex source sets
        `api_key_file = "$CREDENTIALS_DIRECTORY/<name>"`. The paths are read by systemd as
        root when the unit starts and never enter the Nix store, so agenix and sops-nix secret
        paths work as they are.
      '';
    };

    refreshSchedule = lib.mkOption {
      type = lib.types.str;
      default = "daily";
      example = "*-*-* 05:00:00 UTC";
      description = ''
        When to refresh, as a systemd `OnCalendar=` value. Missed runs happen at boot
        (`Persistent=true`), and each run starts up to 30 minutes late at random, so servers
        spread their load on the sources.
      '';
    };

    serve = {
      enable = lib.mkEnableOption "the built-in HTTP server, which logs no requests";
      listen = lib.mkOption {
        type = lib.types.str;
        default = "127.0.0.1:8080";
        description = "The address `paperfeed serve` listens on, as host:port.";
      };
    };

    tailcat = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = !hasExplicitServingOptions;
        defaultText = lib.literalMD "`true`, unless the configuration sets {option}`services.paperfeed.serve.enable` or {option}`services.paperfeed.nginx.enable`";
        description = ''
          Let readers reach the catalog through [Tailcat](https://github.com/tailscale/tailcat)
          with one pairing code, and no open port, domain or certificate. The tunnel forwards
          TCP port 8080 to the built-in server through a dedicated Unix socket.
          Read the code with `sudo cat /run/paperfeed-tailcat/code` and paste it
          in the app's Settings.

          The code holds the tunnel's pre-shared key, so anyone who has it can read the catalog.
          It stays the same across restarts. To replace it, stop `paperfeed-tailcat`, delete
          `/var/lib/private/paperfeed-tailcat/server.private.json` and start it again.
        '';
      };
      package = lib.mkOption {
        type = lib.types.package;
        default = pkgs.callPackage ./tailcat.nix { };
        defaultText = lib.literalExpression "pkgs.callPackage ./nix/tailcat.nix { }";
        description = "The tailcat package.";
      };
    };

    nginx = {
      enable = lib.mkEnableOption "an nginx virtual host for the catalog, with no access or error log";
      virtualHost = lib.mkOption {
        type = lib.types.str;
        default = "";
        example = "papers.example.org";
        description = "The virtual host's server name.";
      };
      enableACME = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = "Passed to the virtual host's `enableACME`. Needs `security.acme` set up.";
      };
      forceSSL = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = ''
          Redirect plain HTTP to HTTPS, except the ACME challenge. The module redirects in its own
          server block instead of passing this to the virtual host's `forceSSL`, which adds a
          port-80 server block that would log every request.
        '';
      };
    };

    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Open port 80 (and 443 with ACME or forceSSL) for nginx, and the built-in server's port when {option}`services.paperfeed.serve.enable` is set. Tailcat needs no open port.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = !cfg.nginx.enable || cfg.nginx.virtualHost != "";
        message = "services.paperfeed.nginx.virtualHost must be set when nginx is enabled.";
      }
      {
        assertion = lib.all (name: builtins.match "[A-Za-z0-9_.-]+" name != null) (lib.attrNames cfg.credentials);
        message = "services.paperfeed.credentials names may hold only letters, digits, '_', '.' and '-'.";
      }
    ];

    users.users.paperfeed = {
      isSystemUser = true;
      group = "paperfeed";
      home = stateDir;
    };
    users.groups.paperfeed = { };

    # World-readable, so nginx can read the catalog. The state holds only paper ids.
    systemd.tmpfiles.settings."10-paperfeed" = {
      ${stateDir}.d = {
        user = "paperfeed";
        group = "paperfeed";
        mode = "0755";
      };
      ${publicDir}.d = {
        user = "paperfeed";
        group = "paperfeed";
        mode = "0755";
      };
    };

    systemd.services.paperfeed-refresh = {
      description = "Refresh the Paper Feed catalog";
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];
      serviceConfig = hardening // {
        Type = "oneshot";
        ExecStart = "${lib.getExe cfg.package} refresh --config ${configFile}";
        StateDirectory = "paperfeed";
        StateDirectoryMode = "0755";
        LoadCredential = lib.mapAttrsToList (name: path: "${name}:${path}") cfg.credentials;
        TimeoutStartSec = "2h";
      };
    };

    systemd.timers.paperfeed-refresh = {
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = cfg.refreshSchedule;
        Persistent = true;
        RandomizedDelaySec = "30min";
      };
    };

    systemd.services.paperfeed = lib.mkIf cfg.serve.enable {
      description = "Serve the Paper Feed catalog";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      serviceConfig = hardening // {
        ExecStart = "${lib.getExe cfg.package} serve --config ${configFile}";
        Restart = "on-failure";
      };
    };

    systemd.sockets.paperfeed-catalog = lib.mkIf cfg.tailcat.enable {
      description = "Paper Feed catalog socket";
      socketConfig = {
        ListenStream = catalogSocket;
        SocketMode = "0666";
        RemoveOnStop = true;
      };
    };

    systemd.services.paperfeed-catalog = lib.mkIf cfg.tailcat.enable {
      description = "Serve the Paper Feed catalog over a Unix socket";
      serviceConfig = hardening // {
        ExecStart = "${lib.getExe cfg.package} serve --config ${configFile} --socket-activation";
        Restart = "on-failure";
      };
    };

    # tailcat prints the pairing code, so none of its output reaches the journal. The code goes
    # only to $RUNTIME_DIRECTORY/code, which only root can read.
    systemd.services.paperfeed-tailcat = lib.mkIf cfg.tailcat.enable {
      description = "Reach the Paper Feed catalog through Tailcat";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      requires = [ "paperfeed-catalog.socket" ];
      after = [
        "network-online.target"
        "paperfeed-catalog.socket"
      ];
      path = [ cfg.tailcat.package ];
      environment.HOME = "%S/paperfeed-tailcat";
      script = ''
        key=$STATE_DIRECTORY/server.private.json
        if [ ! -e "$key" ]; then
          tailcat genkey --key="$STATE_DIRECTORY/new.private.json" --fixed-region --force >/dev/null 2>&1 ||
            { echo "Could not create the Tailcat key. Is the network up?" >&2; exit 1; }
          mv "$STATE_DIRECTORY/new.private.json" "$key"
        fi
        TAILCAT_ADDR_FILE=$RUNTIME_DIRECTORY/code exec tailcat serve --key="$key" ${lib.escapeShellArg "8080:${catalogSocket}"} >/dev/null 2>&1
      '';
      serviceConfig =
        removeAttrs hardening [
          "User"
          "Group"
        ]
        // {
          DynamicUser = true;
          UMask = "0077";
          StateDirectory = "paperfeed-tailcat";
          StateDirectoryMode = "0700";
          RuntimeDirectory = "paperfeed-tailcat";
          RuntimeDirectoryMode = "0700";
          RestrictAddressFamilies = hardening.RestrictAddressFamilies ++ [ "AF_NETLINK" ];
          Restart = "on-failure";
          RestartSec = "30s";
        };
    };

    services.nginx = lib.mkIf cfg.nginx.enable {
      enable = true;
      virtualHosts.${cfg.nginx.virtualHost} = {
        inherit (cfg.nginx) enableACME;
        # One server block for both ports, so plain HTTP gets the same logging as HTTPS and
        # NixOS's ACME challenge location still answers on port 80.
        addSSL = cfg.nginx.forceSSL;
        root = publicDir;
        # Nothing about a request is logged. Every error log line about a request names the
        # client's address and the path, at any level, so the error log goes nowhere. v1 is a
        # symlink to the live generation, so following symlinks is pinned on.
        extraConfig = ''
          access_log off;
          error_log /dev/null;
          disable_symlinks off;
          charset utf-8;
          charset_types application/json;
          gzip on;
          gzip_types application/json;
          add_header Cache-Control "no-cache" always;
        '';
        locations."/" = lib.mkIf cfg.nginx.forceSSL {
          extraConfig = ''
            if ($scheme = http) {
              return 301 https://$host$request_uri;
            }
          '';
        };
        # Earlier catalog generations, and temp files, start with a dot.
        locations."~ /\\.".return = "404";
      };
    };

    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall (
      lib.optionals cfg.nginx.enable ([ 80 ] ++ lib.optional (cfg.nginx.enableACME || cfg.nginx.forceSSL) 443)
      ++ lib.optional cfg.serve.enable servePort
    );
  };
}
