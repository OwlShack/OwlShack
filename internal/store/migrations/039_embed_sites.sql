-- Other sites that may show the web UI inside their own page, one per line; none may unless listed, which stops hidden frames tricking clicks out of the operator.
ALTER TABLE settings ADD COLUMN embed_sites TEXT NOT NULL DEFAULT '';
