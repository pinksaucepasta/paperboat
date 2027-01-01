// The staging catalog for the drill: the shape of components.ts, which wrangler.staging.jsonc's alias replaces with this.
export default {
  vantages: ["vantage-a", "vantage-b"],
  components: [
    {
      id: "api",
      name: "API and sign-in",
      note: "Staging control plane.",
      units: [
        {
          id: "api_health",
          name: "Service ready",
          vantage: "vantage-a",
          slowMs: 3000,
        },
        {
          id: "api_read",
          name: "Public read",
          vantage: "vantage-a",
          slowMs: 3000,
        },
      ],
    },
    {
      id: "relays",
      name: "Relays",
      note: "Staging relay.",
      units: [
        {
          id: "relay_anvitstg",
          name: "Staging relay",
          vantage: "vantage-a",
          slowMs: 3000,
        },
      ],
    },
    {
      id: "edges",
      name: "Edges",
      note: "Staging edge.",
      units: [
        {
          id: "edge_anvitstg",
          name: "Staging edge",
          vantage: "vantage-a",
          slowMs: 3000,
        },
      ],
    },
  ],
}
