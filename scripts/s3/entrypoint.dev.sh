#!/bin/sh
# Local development only (compose service s3): creates the documents bucket
# with a few sample files on first start, then starts versitygw. A directory
# below the posix root is a bucket; the volume keeps it across restarts.
set -eu
root=/data/root
if [ ! -d "$root/documents" ]; then
	mkdir -p "$root/documents/policies" "$root/documents/reports/2026" /data/versions
	printf '# Travel policy\n\nBook trains for trips under four hours.\nExpenses are filed within 30 days.\n' > "$root/documents/policies/travel.md"
	printf '# Security policy\n\nEvery laptop uses full-disk encryption.\nPasswords are never shared.\n' > "$root/documents/policies/security.md"
	printf 'Quarterly report, third quarter 2026.\nRevenue grew by 12 percent.\n' > "$root/documents/reports/2026/q3.txt"
	printf 'Quarterly report, fourth quarter 2026.\nTwo new customers signed.\n' > "$root/documents/reports/2026/q4.txt"
fi
mkdir -p /data/versions
exec versitygw --quiet posix --versioning-dir /data/versions "$root"
