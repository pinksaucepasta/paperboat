"""migration_check.py: which migrations may run before the switch.
Run: python3 tools/release/test_migration_check.py"""
import unittest

import migration_check as mc

UP = "-- +goose Up\nSET lock_timeout = '5s';\n"


class Problems(unittest.TestCase):
    def test_refused(self):
        for sql, why in [
            ("DROP TABLE paperboat.old;", "drops a table"),
            ("ALTER TABLE t DROP COLUMN c;", "drops a column"),
            ("ALTER TABLE t DROP c, ADD COLUMN d int;", "drops a column"),
            ("UPDATE t SET a = 1;", "changes rows (DML)"),
            ("DELETE FROM t;", "changes rows (DML)"),
            ("INSERT INTO t VALUES (1);", "changes rows (DML)"),
            ("WITH x AS (DELETE FROM t RETURNING 1) SELECT 1;", "changes rows (DML)"),
            ("ALTER TABLE t ALTER COLUMN c TYPE bigint;", "changes a column type"),
            ("ALTER TABLE t ALTER c SET DATA TYPE text;", "changes a column type"),
            ("ALTER TABLE t ADD CONSTRAINT k CHECK (a > 0);", "adds a constraint without NOT VALID"),
            ("ALTER TABLE t ADD FOREIGN KEY (a) REFERENCES u(id);", "adds a constraint without NOT VALID"),
            ("ALTER TABLE t ADD CONSTRAINT u UNIQUE (a);", "adds a constraint without NOT VALID"),
            ("ALTER TABLE t RENAME COLUMN a TO b;", "renames a table or column"),
            ("ALTER TABLE t RENAME TO u;", "renames a table or column"),
            ("TRUNCATE t;", "truncates a table"),
            ("ALTER TABLE t ALTER COLUMN c SET NOT NULL;", "sets NOT NULL on a column"),
            ("ALTER TABLE t ADD COLUMN c timestamptz NOT NULL;", "adds a NOT NULL column without a default"),
        ]:
            self.assertEqual(mc.problems(UP + sql), [why], sql)

    def test_allowed(self):
        for sql in [
            "CREATE TABLE t (a int CHECK (a > 0));",
            "ALTER TABLE t ADD COLUMN c int;",
            "ALTER TABLE t ADD COLUMN c int NOT NULL DEFAULT 0;",
            "ALTER TABLE t ADD COLUMN c int, ADD COLUMN d int DEFAULT 1 NOT NULL;",
            "ALTER TABLE t ADD CONSTRAINT k CHECK (a > 0) NOT VALID;",
            "ALTER TABLE t VALIDATE CONSTRAINT k;",
            "ALTER TABLE t DROP CONSTRAINT k;",
            "ALTER TABLE t ALTER COLUMN c DROP NOT NULL;",
            "ALTER TABLE t ALTER COLUMN c DROP DEFAULT;",
            "DROP INDEX CONCURRENTLY i;",
            "CREATE FUNCTION f() RETURNS trigger AS $$ BEGIN DELETE FROM t; RETURN NULL; END $$ LANGUAGE plpgsql;",
            "COMMENT ON TABLE t IS 'drop table t; update t';",
            "-- DROP TABLE t;\nSELECT 1;",
        ]:
            self.assertEqual(mc.problems(UP + sql), [], sql)


class Check(unittest.TestCase):
    def test_only_the_first_schema_is_exempt(self):
        body = UP + "INSERT INTO t VALUES (1);"
        self.assertEqual(mc.check([("00013_schema_x.sql", body)]), [])
        self.assertEqual(len(mc.check([("00014_x.sql", body)])), 1)

    def test_post_deploy_marker_allows(self):
        self.assertEqual(mc.check([("600_drop.sql", mc.MARKER + "\n" + UP + "DROP TABLE t;")]), [])

    def test_pre_after_post_refused(self):
        refused = mc.check([("601_add.sql", UP + "ALTER TABLE t ADD COLUMN c int;"),
                            ("600_drop.sql", mc.MARKER + "\n" + UP + "DROP TABLE t;")])
        self.assertEqual(len(refused), 1)
        self.assertIn("601_add.sql: a pre-deploy migration after post-deploy 600_drop.sql", refused[0])

    def test_drop_in_down_allowed(self):
        body = "-- +goose Up\nALTER TABLE t ADD COLUMN c text;\n\n-- +goose Down\nALTER TABLE t DROP COLUMN c;\n"
        self.assertEqual(mc.check([("555_x.sql", body)]), [])

    def test_drop_in_up_refused_with_down(self):
        body = "-- +goose Up\nALTER TABLE t DROP COLUMN c;\n\n-- +goose Down\nALTER TABLE t ADD COLUMN c text;\n"
        self.assertTrue(any("drops a column" in r for r in mc.check([("555_x.sql", body)])))

    def test_no_down_marker_checks_whole_file(self):
        self.assertTrue(any("drops a column" in r for r in mc.check([("555_x.sql", "ALTER TABLE t DROP COLUMN c;\n")])))

    def test_unmarked_drop_refused(self):
        refused = mc.check([("600_drop.sql", UP + "DROP TABLE t;")])
        self.assertEqual(refused, ["600_drop.sql: drops a table; mark it post-deploy (first line '-- +paperboat post-deploy')"])


if __name__ == "__main__":
    unittest.main()
