-- The KISS modem's own controls (MeshCore 1.19), sent on every connect as it forgets them at a reboot; NULL leaves the modem's own setting.
ALTER TABLE settings ADD COLUMN kiss_agc_reset_secs INTEGER;
ALTER TABLE settings ADD COLUMN kiss_rx_boost INTEGER;
ALTER TABLE settings ADD COLUMN kiss_fem_rx_gain INTEGER;
ALTER TABLE settings ADD COLUMN kiss_fem_tx_gain INTEGER;
