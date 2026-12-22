/**
 * What the pricing page compares (user pricing decisions 2026-10-22). Free and Pro have everything
 * for personal use and differ in limits, bandwidth (`plans` in site.ts) and who can open a public link; Team adds people.
 */
import { auditRetention, flowLogRetention, plans, publicTcp, publicUdp, speeds, addonPrices, addons, topUp } from "./site"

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
      { feature: "Hosted bandwidth", cells: [`${plans[0].bandwidth}/mo`, `${plans[1].bandwidth}/mo`, `${plans[2].bandwidth.replace(" a seat", "/seat")}/mo`] },
      { feature: "Relay speed", cells: [speeds.relay[0], speeds.relay[1], speeds.relay[2]] },
      { feature: "Your own edges and relays", cells: ["Unlimited", "Unlimited", "Unlimited"] },
      { feature: "Direct traffic between your machines", cells: ["Unlimited", "Unlimited", "Unlimited"] },
      { feature: "Machines", cells: limitCells("machines") },
      { feature: "Previews and tunnels running at once", cells: limitCells("publications") },
      { feature: "Public TCP tunnel addresses", cells: [false, publicTcp[1], publicTcp[2]] },
      { feature: "Public UDP tunnel addresses", cells: [false, publicUdp[1], publicUdp[2]] },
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
      { feature: "Private access to ports", cells: [true, true, true] },
      { feature: "Hosts and subnets on a machine's LAN", cells: [true, true, true] },
      { feature: "Exit nodes", cells: [true, true, true] },
      { feature: "ENV: end-to-end encrypted environment variables", cells: [true, true, true] },
      { feature: "Terminal and pb exec recordings, kept on the machine and replayed in the console or CLI", cells: [true, true, true] },
      { feature: "Config sync from a Git repository", cells: [true, true, true] },
    ],
  },
  {
    title: "Public links",
    rows: [
      { feature: "Previews and tunnels over HTTP/1.1, HTTP/2, HTTP/3 and WebSocket", cells: [true, true, true] },
      { feature: "Who can open a public link in a browser", cells: ["You and people you add", "Everyone", "Everyone"] },
      { feature: "APIs and webhooks through a public link", cells: [true, true, true] },
      { feature: "Your own domains, with certificates", cells: [true, true, true] },
      { feature: "Request inspector and replay", cells: [true, true, true] },
      { feature: "Self-hosted relays and tunnel servers", cells: [true, true, true] },
    ],
  },
  {
    title: "Access and people",
    rows: [
      { feature: "Share a live terminal or a preview link", cells: [true, true, true] },
      { feature: "Tags, policy file and API tokens", cells: [true, true, true] },
      { feature: "Audit log kept for", cells: [auditRetention[0], auditRetention[1], auditRetention[2]] },
      { feature: "Network flow logs kept for", cells: [false, flowLogRetention[1], flowLogRetention[2]] },
      { feature: "Team members with lasting access to shared machines", cells: [false, false, true] },
      { feature: "Roles: owner, admin, billing, auditor, member", cells: [false, false, true] },
      { feature: "Single sign-on (SAML, OIDC) and directory sync (SCIM), as add-ons", cells: [false, false, "From $" + addons.sso + "/mo"] },
      { feature: "Audit log export (CSV, JSON) and streaming to your SIEM or S3", cells: [false, false, true] },
      { feature: "Session recordings archived to your own S3 bucket, with recording by rule", cells: [false, false, true] },
      { feature: "Send files to a teammate's offline machine, held encrypted in your own S3 bucket for up to 30 days", cells: [false, false, true] },
      { feature: "Invoices and receipts", cells: [false, true, true] },
    ],
  },
]

export const planNames = plans.map((plan) => plan.name)

export const faq = [
  {
    q: "What exactly do I pay for?",
    a: "Faster traffic through servers we run: edges, which serve your previews and tunnels, and relays, which carry traffic when two machines can't connect directly. Traffic that goes straight between your machines is never counted, on any plan.",
  },
  {
    q: "What happens when I use all my bandwidth?",
    a: `Nothing stops. Traffic through our edges and relays is slowed to ${speeds.after[0]} on Free, or ${speeds.after[1]} on Pro and Team, until the month resets. Browser terminals and direct traffic are never slowed. On a paid plan you can add ${topUp.size} for ${topUp.price}. See <a href="/legal/acceptable-use/#fair-use">fair use</a>.`,
  },
  {
    q: "Are features locked behind a paid plan?",
    a: `Some. Terminals, SSH, files, private access, ENV, config sync, recordings, previews and tunnels work on Free, within its limits. Pro opens public links to everyone and adds public TCP and UDP addresses, network flow logs and extra bandwidth. Team adds what a company needs: members, roles and audit log export, and, for any team size, single sign-on and directory sync as paid add-ons (${addonPrices}). A year of an add-on costs ${addons.yearlyMonths} months.`,
  },
  {
    q: "Do I need Team to share with someone?",
    a: "No. Sharing a live terminal or a preview link works on every plan. On Free, add the people who should open the link by email. Team is for people who use each other's machines every day.",
  },
  {
    q: "What counts as a browser terminal?",
    a: "A terminal open in the web console. Terminals from the pb command are unlimited on every plan. A shared terminal counts once, however many of its 50 possible viewers are watching.",
  },
  {
    q: "What if I host my own relay or tunnel server?",
    a: 'Traffic through servers you run is not counted against your plan. <a href="/features/self-hosting/">Self-hosting</a> works on every plan, including Free.',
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
