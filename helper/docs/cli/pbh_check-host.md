## pbh check-host

Check that this operating system and architecture are supported

### Synopsis

Check that this operating system and architecture are supported, and with an install command's --api and
join token that this machine can use the command (as root, when it is a node already). Changes nothing.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh check-host [flags]
```

### Examples

```
  pbh check-host --api https://api.example.com --join-file /root/pb-join-token
```

### Options

```
      --api string          address of the Paperboat server that made the install command
      --control-ca string   CA certificate file for a private control plane (default: public roots)
  -h, --help                help for check-host
      --join-file string    file with the install command's join token; the installer writes it
      --proxy-file string   file with this network's internet proxy, such as http://proxy.example.test:3128; the installer writes it (pbh install saves it in the settings file)
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

