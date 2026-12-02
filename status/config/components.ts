// The status page's components: which units each has and which vantage points report them. Plain TypeScript so every bundler reads it.
// "@regions" is every probe host: vantage-b (mumbai, below) and a region:<id> for each other region the server lists (lib/nodes.ts expands it).
// vantage-a (oracle) is being retired and only keeps the page fresh while the node probes start: delete its line from "vantages" once region:eu and region:us have reported for 10 minutes.
export default {
  "vantages": [
    "vantage-a",
    "vantage-b",
    "cloudflare"
  ],
  "regions": { "vantage-b": "mumbai" },
  "components": [
    {
      "id": "api",
      "name": "Sign-in & API",
      "note": "New connections and sign-in. Connected machines keep working.",
      "units": [
        {
          "id": "api_health",
          "name": "Service ready",
          "vantages": [
            "@regions",
            "cloudflare"
          ],
          "slowMs": 3000
        },
        {
          "id": "api_read",
          "name": "Public read",
          "vantages": [
            "@regions",
            "cloudflare"
          ],
          "slowMs": 3000
        },
        {
          "id": "api_auth",
          "name": "Signed-in read",
          "vantages": [
            "@regions"
          ],
          "slowMs": 8000
        },
        {
          "id": "api_signin",
          "name": "Sign-in start",
          "vantages": [
            "@regions"
          ],
          "slowMs": 3000
        }
      ]
    },
    {
      "id": "coordination",
      "name": "Machine connections",
      "note": "New terminal, exec and ssh sessions. Open ones keep running.",
      "units": [
        {
          "id": "exec",
          "name": "Exec",
          "vantages": [
            "@regions"
          ],
          "slowMs": 15000
        },
        {
          "id": "ssh",
          "name": "SSH",
          "vantages": [
            "@regions"
          ],
          "slowMs": 15000
        }
      ]
    },
    {
      "id": "relays",
      "name": "Relays",
      "note": "Only used when machines can't connect directly.",
      "units": [],
      "nodes": { "role": "relay", "vantages": ["@regions"], "slowMs": 3000 }
    },
    {
      "id": "edges",
      "name": "Edges",
      "note": "Public ingress for previews and tunnels.",
      "units": [
        {
          "id": "previews",
          "name": "Previews",
          "vantages": [
            "@regions"
          ],
          "slowMs": 15000
        }
      ],
      "nodes": { "role": "edge", "vantages": ["@regions"], "slowMs": 5000 }
    },
    {
      "id": "tunnels",
      "name": "Tunnels",
      "note": "Public HTTP tunnels to your machines.",
      "units": [
        {
          "id": "tunnel_url",
          "name": "Public tunnel",
          "vantages": [
            "@regions"
          ],
          "slowMs": 8000
        }
      ]
    },
    {
      "id": "transfers",
      "name": "File transfers",
      "note": "Sending files between machines.",
      "units": [
        {
          "id": "send",
          "name": "Send",
          "vantages": [
            "@regions"
          ],
          "slowMs": 20000
        }
      ]
    },
    {
      "id": "environment",
      "name": "Environment variables",
      "note": "End-to-end encrypted ENV delivered to your machines.",
      "units": [
        {
          "id": "env",
          "name": "Delivery",
          "vantages": [
            "@regions"
          ],
          "slowMs": 20000
        }
      ]
    },
    {
      "id": "console",
      "name": "Console",
      "note": "The web console.",
      "units": [
        {
          "id": "console_load",
          "name": "Page load",
          "vantages": [
            "@regions",
            "cloudflare"
          ],
          "slowMs": 5000
        }
      ]
    },
    {
      "id": "updates",
      "name": "Updates & releases",
      "note": "Downloading new versions.",
      "units": [
        {
          "id": "release_meta",
          "name": "Release metadata",
          "vantages": [
            "@regions",
            "cloudflare"
          ],
          "slowMs": 5000
        }
      ]
    },
    {
      "id": "website",
      "name": "Website",
      "note": "The website and docs.",
      "units": [
        {
          "id": "website_home",
          "name": "Home page",
          "vantages": [
            "@regions",
            "cloudflare"
          ],
          "slowMs": 5000
        }
      ]
    }
  ]
}
