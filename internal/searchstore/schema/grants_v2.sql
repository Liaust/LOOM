WITH namespace AS (
    SELECT oid, nspowner, nspacl FROM pg_namespace WHERE nspname = 'search_projection'
), grants AS (
    SELECT '' AS object, g.grantee, g.privilege_type, g.is_grantable
    FROM namespace n CROSS JOIN LATERAL aclexplode(n.nspacl) g
    WHERE g.grantee <> n.nspowner
    UNION ALL
    SELECT c.relname::text, g.grantee, g.privilege_type, g.is_grantable
    FROM pg_class c JOIN namespace n ON n.oid = c.relnamespace
    CROSS JOIN LATERAL aclexplode(c.relacl) g
    WHERE g.grantee <> n.nspowner
    UNION ALL
    SELECT c.relname::text || '.' || a.attname, g.grantee, g.privilege_type, g.is_grantable
    FROM pg_class c JOIN namespace n ON n.oid = c.relnamespace
    JOIN pg_attribute a ON a.attrelid = c.oid
    CROSS JOIN LATERAL aclexplode(a.attacl) g
    WHERE g.grantee <> n.nspowner
), actual AS (
    SELECT g.object, coalesce(r.rolname::text, ''), g.privilege_type, g.is_grantable
    FROM grants g LEFT JOIN pg_roles r ON r.oid = g.grantee
), expected(object, role, privilege, grantable) AS (
    VALUES
        ('', 'loom_search_writer', 'USAGE', false),
        ('', 'loom_search_reader', 'USAGE', false),
        ('schema_version', 'loom_search_writer', 'SELECT', false),
        ('schema_version', 'loom_search_reader', 'SELECT', false),
        ('frontier', 'loom_search_writer', 'SELECT', false),
        ('frontier', 'loom_search_writer', 'INSERT', false),
        ('frontier', 'loom_search_writer', 'UPDATE', false),
        ('payload', 'loom_search_writer', 'SELECT', false),
        ('payload', 'loom_search_writer', 'INSERT', false),
        ('payload', 'loom_search_writer', 'UPDATE', false),
        ('payload', 'loom_search_writer', 'DELETE', false),
        ('payload', 'loom_search_reader', 'SELECT', false),
        ('passage', 'loom_search_writer', 'SELECT', false),
        ('passage', 'loom_search_writer', 'INSERT', false),
        ('passage', 'loom_search_reader', 'SELECT', false)
)
SELECT NOT EXISTS (SELECT * FROM actual EXCEPT ALL SELECT * FROM expected)
   AND NOT EXISTS (SELECT * FROM expected EXCEPT ALL SELECT * FROM actual)
