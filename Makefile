# load-image: export a local Docker image and import it into containerd on one
# or more Kubernetes nodes.
#
# Usage:
#   make load-image IMAGE=my-app:dev NODES="192.0.1.1 192.0.1.2" SSH_USER=user

SHELL := /bin/sh

SSH_USER ?= $(shell id -un)

.PHONY: load-image

load-image:
	@if [ -z "$(strip $(IMAGE))" ]; then \
		echo "error: IMAGE is required (e.g. make load-image IMAGE=my-app:dev NODES=\"192.0.1.1 192.0.1.2\")" >&2; \
		exit 1; \
	fi
	@if [ -z "$(strip $(NODES))" ]; then \
		echo "error: NODES is required (space-separated node IP addresses)" >&2; \
		exit 1; \
	fi
	@set -e; \
	image='$(IMAGE)'; \
	archive_name=$$(printf '%s' "$$image" | sed 's/[^A-Za-z0-9._-]/-/g'); \
	archive_name="$${archive_name:-image}"; \
	local_archive="/tmp/$${archive_name}.tar"; \
	remote_archive="/tmp/$${archive_name}.tar"; \
	trap 'status=$$?; rm -f "$$local_archive"; exit $$status' EXIT; \
	echo "Saving image $$image to $$local_archive"; \
	docker save -o "$$local_archive" "$$image"; \
	for node in $(NODES); do \
		echo "Copying $$local_archive to $(SSH_USER)@$$node:$$remote_archive"; \
		if ! scp -o BatchMode=yes -o StrictHostKeyChecking=accept-new "$$local_archive" "$(SSH_USER)@$$node:$$remote_archive"; then \
			echo "error: failed to copy image archive to $$node" >&2; \
			ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new "$(SSH_USER)@$$node" "rm -f '$$remote_archive'" || true; \
			exit 1; \
		fi; \
		echo "Importing image $$image into containerd (namespace k8s.io) on $$node"; \
		if ! ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new "$(SSH_USER)@$$node" "sudo ctr -n k8s.io images import '$$remote_archive'"; then \
			echo "error: failed to import image on $$node" >&2; \
			ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new "$(SSH_USER)@$$node" "rm -f '$$remote_archive'" || true; \
			exit 1; \
		fi; \
		echo "Removing $$remote_archive on $$node"; \
		ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new "$(SSH_USER)@$$node" "rm -f '$$remote_archive'"; \
	done; \
	echo "Removing local archive $$local_archive"; \
	rm -f "$$local_archive"; \
	echo "Image $$image loaded on all nodes."
