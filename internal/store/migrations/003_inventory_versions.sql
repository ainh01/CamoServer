-- Every writer, including archive and background updates, advances the edit token.
CREATE FUNCTION advance_inventory_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := GREATEST(clock_timestamp(), OLD.updated_at + interval '1 microsecond');
    RETURN NEW;
END;
$$;

CREATE TRIGGER proxy_version BEFORE UPDATE ON proxies
    FOR EACH ROW EXECUTE FUNCTION advance_inventory_version();
CREATE TRIGGER google_version BEFORE UPDATE ON google_accounts
    FOR EACH ROW EXECUTE FUNCTION advance_inventory_version();
CREATE TRIGGER roblox_version BEFORE UPDATE ON roblox_accounts
    FOR EACH ROW EXECUTE FUNCTION advance_inventory_version();
