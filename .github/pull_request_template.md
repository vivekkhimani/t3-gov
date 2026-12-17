## Slice / Summary
<!-- Link the slice from docs/plan.md (1 PR = 1 vertical slice) -->

## Verification
- [ ] `go vet ./...`
- [ ] `go test -race -count=1 ./...`
- [ ] `golangci-lint run ./...`
- [ ] `make cross-build` (darwin/arm64, darwin/amd64, linux/arm64, linux/amd64)
- [ ] `cmd/gov` has zero cloud SDK imports (`TestZeroCloudSDKImports`)
- [ ] Checked off slice in `docs/plan.md` (if complete)
