/**
 * What the pricing page compares. Free and Pro have everything
 * for personal use and differ in limits, bandwidth (`plans` in site.ts) and who can open a public link; Team adds people.
 */
import { auditRetention, flowLogRetention, plans, rawTunnels, speeds, samlAddon, topUp } from "./site"

const limitCells = (key: "machines" | "publications" | "browserTerminals"): [PlanCell, PlanCell, PlanCell] => [
  plans[0][key],
  plans[1][key],
  plans[2][key],
]

/** One row per feature: true is included, false is not, a string is shown as it is. */
export type PlanCell = boolean | string
export const featureGroups: { title: string; rows: { feature: string; cells: [PlanCell, PlanCell, PlanCell] }[] }[] = [
  {
    title: "Limits",
    rows: [
      {
        feature: "Hosted bandwidth",
        cells: [
          `${plans[0].bandwidth}/mo`,
          `${plans[1].bandwidth}/mo`,
          `${plans[2].bandwidth.replace(" a seat", "/seat")}/mo`,
        ],
      },
      { feature: "Relay speed", cells: [speeds.relay[0], speeds.relay[1], speeds.relay[2]] },
      { feature: "Traffic through your own region", cells: ["Unlimited", "Unlimited", "Unlimited"] },
      { feature: "Direct traffic between your machines", cells: ["Unlimited", "Unlimited", "Unlimited"] },
      { feature: "Machines", cells: limitCells("machines") },
      { feature: "Tunnels running at once", cells: limitCells("publications") },
      { feature: "TCP and UDP tunnels", cells: [false, rawTunnels[1], rawTunnels[2]] },
      { feature: "Terminals open in the web console at once", cells: limitCells("browserTerminals") },
      { feature: "Terminals from the pb command", cells: ["Unlimited", "Unlimited", "Unlimited"] },
      { feature: `Extra bandwidth, ${topUp.price} per ${topUp.size}`, cells: [false, true, true] },
    ],
  },
  {
    title: "On your machines",
    rows: [
      { feature: "Terminals that survive a dropped connection, with replay", cells: [true, true, true] },
      { feature: "Remote commands", cells: [true, true, true] },
      { feature: "SSH, SCP, SFTP and rsync with managed keys", cells: [true, true, true] },
      { feature: "File sending and the Inbox", cells: [true, true, true] },
      { feature: "Private access to every port, over TCP and UDP", cells: [true, true, true] },
      { feature: "Whole home and office networks, through one machine", cells: [true, true, true] },
      { feature: "Exit nodes", cells: [true, true, true] },
      { feature: "Private names on your own domain", cells: [true, true, true] },
      { feature: "Android app, early", cells: [true, true, true] },
      { feature: "MCP server for AI agents", cells: [true, true, true] },
      { feature: "ENV: end-to-end encrypted environment variables", cells: [true, true, true] },
      {
        feature: "Terminal and pb exec recordings, kept on the machine and replayed in the console or CLI",
        cells: [true, true, true],
      },
      { feature: "Config sync from a Git repository", cells: [true, true, true] },
    ],
  },
  {
    title: "Tunnels",
    rows: [
      { feature: "Tunnels over HTTP/1.1, HTTP/2, HTTP/3 and WebSocket", cells: [true, true, true] },
      { feature: "Who can open a public link", cells: ["You and people you add", "Everyone", "Everyone"] },
      { feature: "Access keys for scripts and webhooks", cells: [true, true, true] },
      { feature: "Your own domains, with certificates", cells: [true, true, true] },
      { feature: "Request inspector and replay", cells: [true, true, true] },
      { feature: "Your own region, on your own server", cells: [true, true, true] },
    ],
  },
  {
    title: "Access and people",
    rows: [
      { feature: "Share a live terminal or a public link", cells: [true, true, true] },
      { feature: "Share a recording by link", cells: ["With people you name", "With everyone", "With everyone"] },
      { feature: "Access rules in one file, tags and API tokens", cells: [true, true, true] },
      { feature: "Audit log kept for", cells: [auditRetention[0], auditRetention[1], auditRetention[2]] },
      { feature: "Network flow logs kept for", cells: [false, flowLogRetention[1], flowLogRetention[2]] },
      { feature: "Team members with lasting access to shared machines", cells: [false, false, true] },
      { feature: "Roles: owner, admin, billing, auditor, member", cells: [false, false, true] },
      { feature: "Company sign-in (OpenID Connect) and directory sync (SCIM 2.0)", cells: [false, false, true] },
      { feature: "Company sign-in over SAML, as an add-on", cells: [false, false, samlAddon.price] },
      {
        feature: "Audit log export (CSV, JSON), and sending it to your server or S3 bucket",
        cells: [false, false, true],
      },
      {
        feature: "Session recordings archived to your own S3 bucket, with recording by rule",
        cells: [false, false, true],
      },
      {
        feature: "Send files to a teammate's offline machine, held encrypted in your own S3 bucket for up to 30 days",
        cells: [false, false, true],
      },
      { feature: "Invoices and receipts", cells: [false, true, true] },
    ],
  },
]

export const planNames = plans.map((plan) => plan.name)

export const faq = [
  {
    q: "What exactly do I pay for?",
    a: "Faster traffic through servers we run: edges, which serve your tunnels, and relays, which carry traffic when two machines can't connect directly. Traffic that goes straight between your machines is never counted, on any plan.",
  },
  {
    q: "What happens when I use all my bandwidth?",
    a: `Nothing stops. Traffic through our edges and relays is slowed to ${speeds.after[0]} on Free, or ${speeds.after[1]} on Pro and Team, until the month resets. Direct traffic is never slowed. Typing and output in browser terminals don't count and aren't slowed with it (they have their own abuse limit of 10 Mbit/s a workspace); files you upload from the browser do count. On a paid plan you can add ${topUp.size} for ${topUp.price}. See <a href="/legal/acceptable-use/#fair-use">fair use</a>.`,
  },
  {
    q: "Are features locked behind a paid plan?",
    a: `Some. Terminals, SSH, files, private access, ENV, config sync, recordings and tunnels work on Free, within its limits. Pro opens public links to everyone and adds TCP and UDP tunnels, network flow logs and extra bandwidth. Team adds what a company needs: members, roles, audit log export, company sign-in with OpenID Connect and directory sync. SAML is a paid add-on (${samlAddon.price}); a year of it costs ${samlAddon.yearlyMonths} months.`,
  },
  {
    q: "Do I need Team to share with someone?",
    a: "No. Sharing a live terminal or a public link works on every plan. On Free, add the people who should open the link by email. Team is for people who use each other's machines every day.",
  },
  {
    q: "What counts as a browser terminal?",
    a: "A terminal open in the web console. Terminals from the pb command are unlimited on every plan. A shared terminal counts once, however many of its 50 possible viewers are watching.",
  },
  {
    q: "What if I run my own region?",
    a: 'Traffic through it is not counted against your plan, and tunnels on it have no plan limit. It works on every plan, including Free. You can also run <a href="/features/self-hosting/">all of Paperboat</a> on your own servers for free, with no plan limits.',
  },
  {
    q: "What if a payment fails?",
    a: "Paid benefits stay for 7 days while the payment is retried. After that the workspace drops to the free limits until the payment goes through. Your machines, sessions and settings are untouched.",
  },
  {
    q: "What happens to my machines if I cancel?",
    a: "You move back to Free. Machines, terminals and settings stay; only the limits change.",
  },
]
