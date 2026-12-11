GCS_BUCKET   := gs://get-somewear-app/atakplugin
GSUTIL_FLAGS := -h "Cache-Control:no-cache, no-store, must-revalidate"

HOSTS_CONF ?= $(abspath $(dir $(lastword $(MAKEFILE_LIST)))/../../../beam/script/dev-hosts.conf)

DEVICES_ARM64     = $(shell awk 'NF >= 2 && substr($$1,1,1) != sprintf("%c",35) && $$2 == "linux" { print $$1 }' $(HOSTS_CONF))
DEVICES_MAC_ARM64 = $(shell awk 'NF >= 2 && substr($$1,1,1) != sprintf("%c",35) && $$2 == "mac" { print $$1 }' $(HOSTS_CONF))
DEVICES_LOCAL     = $(shell awk 'NF >= 2 && substr($$1,1,1) != sprintf("%c",35) && $$2 == "local" { print $$1 }' $(HOSTS_CONF))
BEAM_JAR          := ../../../beam/app/build/libs/somewear-beam.jar

.DEFAULT_GOAL := build
.PHONY: build dev start ship-rpc ship-beam-jar versions clean

build:
	npm run build

dev:
	npm run dev

start:
	npm start

# Upload rpc binaries and installer to GCS so install-rpc.sh works.
ship-rpc:
	$(MAKE) -C ../../rpc build-all
	gsutil -m $(GSUTIL_FLAGS) cp -a public-read \
		../../rpc/bin/rpc_darwin_arm64 \
		../../rpc/bin/rpc_darwin_amd64 \
		../../rpc/bin/rpc_linux_arm64 \
		../../rpc/bin/rpc_linux_amd64 \
		../../rpc/install-rpc.sh \
		"$(GCS_BUCKET)/"
	@echo "rpc published to https://get.somewear.app/atakplugin/"

# Push the local beam dev jar to all SSH devices and restart the daemon.
ship-beam-jar:
	@test -r "$(HOSTS_CONF)" || { echo "Dev hosts file not found: $(HOSTS_CONF)"; exit 1; }
	@for host in $(DEVICES_ARM64); do \
		echo "→ beam.jar → $$host"; \
		rsync -az $(BEAM_JAR) $$host:/tmp/beam.jar; \
		ssh $$host "cp /tmp/beam.jar /usr/bin/beam.jar && rm /tmp/beam.jar && beam daemon stop; sleep 2; beam daemon start &"; \
		echo "  done $$host"; \
	done
	@for host in $(DEVICES_MAC_ARM64); do \
		echo "→ beam.jar → $$host (mac)"; \
		rsync -az $(BEAM_JAR) $$host:/tmp/beam.jar; \
		ssh $$host "cp /tmp/beam.jar ~/bin/beam.jar && rm /tmp/beam.jar && ~/bin/beam daemon stop; sleep 2; ~/bin/beam daemon start &"; \
		echo "  done $$host"; \
	done

# Print Beam and RPC versions from every active entry in beam/script/dev-hosts.conf.
versions:
	@test -r "$(HOSTS_CONF)" || { echo "Dev hosts file not found: $(HOSTS_CONF)"; exit 1; }
	@failed=0; \
	printf '%-32s %-38s %s\n' HOST BEAM RPC; \
	printf '%-32s %-38s %s\n' '--------------------------------' '--------------------------------------' '--------------------------------------'; \
	query_versions() { \
		host="$$1"; os="$$2"; \
		case "$$os" in \
			linux) result=$$(ssh -o BatchMode=yes -o ConnectTimeout=8 "$$host" 'beam=$$(/usr/bin/beam -b version 2>&1) || beam="UNAVAILABLE"; rpc=$$(~/bin/rpc --version 2>&1) || rpc="UNAVAILABLE"; printf "%s|%s" "$$beam" "$$rpc"') || result='UNREACHABLE|UNREACHABLE' ;; \
			mac) result=$$(ssh -o BatchMode=yes -o ConnectTimeout=8 "$$host" 'beam=$$(~/bin/beam -b version 2>&1) || beam="UNAVAILABLE"; rpc=$$(~/bin/rpc --version 2>&1) || rpc="UNAVAILABLE"; printf "%s|%s" "$$beam" "$$rpc"') || result='UNREACHABLE|UNREACHABLE' ;; \
			local) beam=$$("$$HOME/bin/beam" -b version 2>&1) || beam=UNAVAILABLE; rpc=$$("$$HOME/bin/rpc" --version 2>&1) || rpc=UNAVAILABLE; result="$$beam|$$rpc" ;; \
		esac; \
		beam=$${result%%|*}; rpc=$${result#*|}; \
		printf '%-32s %-38s %s\n' "$$host ($$os)" "$$beam" "$$rpc"; \
		case "$$result" in *UNAVAILABLE*|*UNREACHABLE*) failed=1 ;; esac; \
	}; \
	for host in $(DEVICES_ARM64); do query_versions "$$host" linux; done; \
	for host in $(DEVICES_MAC_ARM64); do query_versions "$$host" mac; done; \
	for host in $(DEVICES_LOCAL); do query_versions "$$host" local; done; \
	exit $$failed

clean:
	rm -rf dist
