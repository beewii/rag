#!/bin/sh
# Local development only (compose service smb): lays out the documents share
# with a few sample files on first start, then starts the entrypoint of the
# image. The volume keeps the share across restarts.
set -eu
share=/shared/documents
if [ ! -d "$share" ]; then
	mkdir -p "$share/legal/contracts" "$share/hr"
	printf 'Service agreement between Example Corp and its supplier.\nTerm: two years, renewable.\n' > "$share/legal/contracts/supplier.txt"
	printf '# Onboarding\n\nNew employees receive their laptop on the first day.\n' > "$share/hr/onboarding.md"
	printf '# Leave policy\n\nEach employee has 25 days of paid leave per year.\n' > "$share/hr/leave.md"
	chmod -R a+rwX "$share"
fi
exec /usr/bin/samba.sh
