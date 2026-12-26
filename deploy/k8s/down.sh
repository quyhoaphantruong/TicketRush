#!/usr/bin/env bash
# Deletes the local cluster and everything in it: accounts, bookings, the signing key.
# To pause it and keep the data instead: k3d cluster stop ticketrush
set -euo pipefail
k3d cluster delete ticketrush
