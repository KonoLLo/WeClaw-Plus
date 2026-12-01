# 本地/测试统一版本号：不随每次修改递增；只有发布到仓库时才用正式版本。
TEST_VERSION ?= 1.6.10-dev
MODULE := github.com/fastclaw-ai/weclaw

dev:
	air -c .air.toml start

# 本地/测试构建：固定测试版本号
.PHONY: build-test
build-test:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
		-ldflags "-s -w -X $(MODULE)/cmd.Version=$(TEST_VERSION)" \
		-o dist/weclaw-linux-amd64-$(TEST_VERSION) .

# 发布构建：必须显式指定正式版本，杜绝随手升号
.PHONY: build-release
build-release:
	@if [ -z "$(VERSION)" ]; then echo "发布构建需要 VERSION=x.y.z"; exit 1; fi
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
		-ldflags "-s -w -X $(MODULE)/cmd.Version=$(VERSION)" \
		-o dist/weclaw-linux-amd64-$(VERSION) .
