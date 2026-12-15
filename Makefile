HOST_IP ?= $(shell ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($$i=="src") {print $$(i+1); exit}}')
ifeq ($(HOST_IP),)
HOST_IP := $(shell ipconfig getifaddr en0 2>/dev/null)
endif

.PHONY: up down logs pull restart build-local check-ip

# Without HOST_IP the served router script keeps the your-server placeholder
check-ip:
	@test -n "$(HOST_IP)" || { echo "HOST_IP is empty: set it, e.g. make up HOST_IP=10.0.0.5"; exit 1; }

up: check-ip
	HOST_IP=$(HOST_IP) docker compose up -d

down:
	docker compose down

logs:
	docker compose logs -f

pull:
	docker compose pull

restart: check-ip pull
	HOST_IP=$(HOST_IP) docker compose up -d --force-recreate

build-local: check-ip
	docker build -t ghcr.io/mogilevich/mikrotik-rule-toggle:latest .
	HOST_IP=$(HOST_IP) docker compose up -d --force-recreate
