// Package traybin carries the menu bar app (cmd/pb-tray) inside pb, so the one signed pb release and its update
// install both: paperboatd places the app from Binary (hostinstall.EnsureTray). A release build puts the app built
// for the same platform at pb-tray and builds pb with -tags traybundle (cli/tools/build-release-asset.sh); a build
// without the tag carries none, and EnsureTray then places nothing.
package traybin
