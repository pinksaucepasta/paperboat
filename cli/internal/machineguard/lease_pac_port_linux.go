package machineguard

// LeasePACPort is the loopback port of the guard's PAC endpoint: one only root can open, so that no other user takes it while the
// guard restarts.
const LeasePACPort = 739
