# Copyright 2026 Furkan Anıl Öztaş
# SPDX-License-Identifier: Apache-2.0

DIST_ARCH ?= amd64

.PHONY: dist
dist:
	sh scripts/dist.sh "$(DIST_ARCH)"
