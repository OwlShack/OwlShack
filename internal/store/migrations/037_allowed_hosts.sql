-- Names besides IP addresses and local ones that a browser may reach the web UI by, one per line; any other is refused, which stops DNS rebinding.
ALTER TABLE settings ADD COLUMN allowed_hosts TEXT NOT NULL DEFAULT '';
