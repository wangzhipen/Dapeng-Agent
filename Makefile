.PHONY: dev web build test eval run docker

web:
	cd web && npm ci --no-audit --no-fund && npm run build

build: web
	go build -o dapeng-agent ./cmd/dapeng-agent

run:
	go run ./cmd/dapeng-agent serve

test:
	test -z "$$(gofmt -l .)" && go vet ./... && go test -race ./...

eval:
	go run ./cmd/dapeng-agent eval -versions v1,v2,v3
	go run ./cmd/dapeng-agent retrieval -k 3

docker:
	docker compose up -d --build
