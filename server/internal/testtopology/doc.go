// The rest of this package builds only under the topology build tag. This untagged file keeps the package
// buildable without it, so a test run that names every package (go test ./internal/testtopology) reports
// "no test files" instead of a setup failure.

package testtopology
