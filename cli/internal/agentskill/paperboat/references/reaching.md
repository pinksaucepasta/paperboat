# Reaching machines, devices and networks

Everything here works only on the person's computers with pb and on phones with the app. Nobody gets a public link.

## A port on a machine

It needs no setup. Ports 80, 443 and 1024 to 65535 already have a name:

- a web app: `https://3000.homelab.<domain>`; `pb config local-access show` prints the domain;
- anything else, such as a database, on a local port of this computer:

  ```sh
  pb access machine db --port 5432 --listen 127.0.0.1:5432
  ```

  It runs until you stop it, so start it in the background and end it when you are done. Without `--listen` it picks a free
  port and prints it. Never listen on `0.0.0.0` without asking: that opens the port to the whole network.

## Services: names for apps, devices and networks

```sh
pb service ls --json
pb service publish homelab 3000 --name app
pb discover homelab --json
pb service publish homelab 192.168.1.20 --name nas --ports 22,443
pb service publish homelab 8000 --name dashboard --on nas
pb service publish homelab 192.168.1.0/24 --name home
pb service unpublish app.homelab
```

- In order: an app on the machine, a device the machine can see, an app on that device, every device of a network.
- Only the person can reach a new one, unless an access rule that is there already lets others in. So ask before you publish.
- The answer has the name in `fqdn`. An app on a device (`--on`) opens in a browser only.
- Letting others in is an access rule in the team's policy: the person's decision, in the console or with `pb policy set`.
- For a web link to a device: `pb tunnel create cam --service camera:80 --private --wait --json`.
- `pb wake nas.homelab` turns on a published device that sleeps.

## Exit node: browse through another machine

Websites then see that machine's address. It changes all browsing on this computer, so ask before `use` and `offer`:

```sh
pb exit status --json
pb exit offer homelab
pb exit use homelab
pb exit off
```

- It covers browsers and programs that follow the system proxy. Others need the SOCKS5 address from `pb exit status`; UDP,
  such as calls and games, goes out directly.
- For one request use that address, for example with curl's `-x`, or run the command on the machine with `pb exec`.
- If the machine goes offline, browsing stops instead of going out directly. `pb exit off` ends that.
