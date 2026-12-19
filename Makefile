BINARY := terraform-provider-dhbwcloud

.PHONY: build test testacc docs install-local

build:
	go build -o $(BINARY) .

test:
	go test ./... -count=1

testacc:
	TF_ACC=1 go test ./... -count=1 -timeout 30m

docs:
	go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs generate --provider-name dhbwcloud

# Builds the provider into ~/go/bin, where the dev_overrides block in ~/.tofurc points (see README.md).
install-local:
	go install .
