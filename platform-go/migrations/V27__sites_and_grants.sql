-- V27: shared site master + module-scoped access grants.
-- Each existing store becomes one site (site.id = store.id) so the mapping is lossless and reversible.

CREATE TABLE site (
    id         UUID PRIMARY KEY,
    code       VARCHAR(64)  NOT NULL UNIQUE,
    name       VARCHAR(255) NOT NULL,
    type       VARCHAR(32)  NOT NULL DEFAULT 'WAREHOUSE',   -- WAREHOUSE | PROJECT_SITE | PLANT (reserved for O&M)
    status     VARCHAR(32)  NOT NULL DEFAULT 'ACTIVE',      -- ACTIVE | CLOSING | CLOSED
    created_at TIMESTAMPTZ  NOT NULL DEFAULT now(),
    CONSTRAINT site_type_chk   CHECK (type   IN ('WAREHOUSE','PROJECT_SITE','PLANT')),
    CONSTRAINT site_status_chk CHECK (status IN ('ACTIVE','CLOSING','CLOSED'))
);

CREATE SEQUENCE site_code_seq;
ALTER TABLE store ADD COLUMN site_id UUID REFERENCES site(id);

INSERT INTO site (id, code, name, type, status, created_at)
SELECT s.id,
       'S-' || lpad((row_number() OVER (ORDER BY s.created_at, s.name))::text, 4, '0'),
       s.name,
       CASE WHEN s.type = 'CENTRAL' THEN 'WAREHOUSE' ELSE 'PROJECT_SITE' END,
       CASE WHEN s.closing THEN 'CLOSING' WHEN NOT s.active THEN 'CLOSED' ELSE 'ACTIVE' END,
       s.created_at
FROM store s;

UPDATE store SET site_id = id;
SELECT setval('site_code_seq', (SELECT count(*) FROM site) + 1, false);
ALTER TABLE store ALTER COLUMN site_id SET NOT NULL;

-- The Java app (and any other writer) still inserts stores without a site: create it automatically,
-- and keep the site status in step with store.active / store.closing.
CREATE FUNCTION trg_store_site_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.site_id IS NULL THEN
        NEW.site_id := NEW.id;
        INSERT INTO site (id, code, name, type, status)
        VALUES (NEW.id, 'S-' || lpad(nextval('site_code_seq')::text, 4, '0'), NEW.name,
                CASE WHEN NEW.type = 'CENTRAL' THEN 'WAREHOUSE' ELSE 'PROJECT_SITE' END, 'ACTIVE')
        ON CONFLICT (id) DO NOTHING;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER trg_store_site_insert BEFORE INSERT ON store FOR EACH ROW EXECUTE FUNCTION trg_store_site_insert();

CREATE FUNCTION trg_store_site_sync() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE site SET name = NEW.name,
        status = CASE WHEN NEW.closing THEN 'CLOSING' WHEN NOT NEW.active THEN 'CLOSED' ELSE 'ACTIVE' END
    WHERE id = NEW.site_id;
    RETURN NEW;
END $$;
CREATE TRIGGER trg_store_site_sync AFTER UPDATE OF name, active, closing ON store FOR EACH ROW EXECUTE FUNCTION trg_store_site_sync();
CREATE INDEX idx_store_site ON store(site_id);

-- site_id NULL = all sites for that module.
CREATE TABLE access_grant (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    UUID        NOT NULL REFERENCES app_users(id) ON DELETE CASCADE,
    module     VARCHAR(16) NOT NULL,
    role       VARCHAR(64) NOT NULL,
    site_id    UUID        REFERENCES site(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by UUID,
    CONSTRAINT access_grant_module_chk CHECK (module IN ('stores','om'))
);
CREATE UNIQUE INDEX uq_access_grant
    ON access_grant (user_id, module, role, COALESCE(site_id, '00000000-0000-0000-0000-000000000000'::uuid));
CREATE INDEX idx_access_grant_user ON access_grant(user_id);

-- Backfill 1: global roles -> all sites.
INSERT INTO access_grant (user_id, module, role, site_id)
SELECT r.user_id, 'stores', r.role, NULL
FROM app_user_roles r
WHERE r.role IN ('SYSTEM_ADMINISTRATOR','CENTRAL_STORE_MANAGER');

-- Backfill 2: site managers (without a global role) -> the same three ownership sources the Java app used:
--   store.manager_id, app_users.assigned_store_id, project_employees -> project.site_store_id.
INSERT INTO access_grant (user_id, module, role, site_id)
SELECT DISTINCT r.user_id, 'stores', 'SITE_STORE_MANAGER', own.store_id
FROM app_user_roles r
JOIN LATERAL (
    SELECT s.id AS store_id FROM store s WHERE s.manager_id = r.user_id
    UNION
    SELECT u.assigned_store_id FROM app_users u WHERE u.id = r.user_id AND u.assigned_store_id IS NOT NULL
    UNION
    SELECT p.site_store_id FROM project p JOIN project_employees pe ON pe.project_id = p.id WHERE pe.app_user_id = r.user_id
) own ON TRUE
WHERE r.role = 'SITE_STORE_MANAGER'
  AND NOT EXISTS (SELECT 1 FROM app_user_roles g WHERE g.user_id = r.user_id
                  AND g.role IN ('SYSTEM_ADMINISTRATOR','CENTRAL_STORE_MANAGER'));
