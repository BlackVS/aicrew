"""The simulation's queries of aicrewd's store, prepared against a store the
product creates, so a wrong table or column fails here and not in the
simulation's run (task 01a2607b-3504).

    python3 e2e/pilotsim/storequeries_test.py

It needs Go: the store is created by e2e/pilotsim/cmd/simstore. Every SQL
string of the simulation's Python files is prepared with EXPLAIN, which
SQLite refuses for a table or column the schema does not have. A query
formatted with a name of its module (cycle.CATEGORY) is formatted first.
"""
import ast
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
SQL_START = ("SELECT ", "UPDATE ", "INSERT ", "DELETE ", "WITH ")


def module_names(tree):
    """The module's top-level string constants, by name."""
    names = {}
    for node in tree.body:
        if isinstance(node, ast.Assign) and isinstance(node.value, ast.Constant) and isinstance(node.value.value, str):
            for t in node.targets:
                if isinstance(t, ast.Name):
                    names[t.id] = node.value.value
    return names


def queries(path):
    """Each SQL string of the file, as (line, text)."""
    with open(path, encoding="utf-8") as f:
        tree = ast.parse(f.read(), path)
    names = module_names(tree)
    found, inner = [], set()
    for node in ast.walk(tree):
        if (isinstance(node, ast.BinOp) and isinstance(node.op, ast.Mod) and isinstance(node.left, ast.Constant)
                and isinstance(node.left.value, str) and node.left.value.lstrip().upper().startswith(SQL_START)):
            args = node.right.elts if isinstance(node.right, ast.Tuple) else [node.right]
            if not all(isinstance(a, ast.Name) and a.id in names for a in args):
                raise AssertionError("%s:%d: a query formatted with something other than a module constant" %
                                     (path, node.lineno))
            found.append((node.lineno, node.left.value % tuple(names[a.id] for a in args)))
            inner.add(id(node.left))
    for node in ast.walk(tree):
        if (isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in inner
                and node.value.lstrip().upper().startswith(SQL_START)):
            found.append((node.lineno, node.value))
    return found


class StoreQueries(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.mkdtemp()
        cls.db_path = os.path.join(cls.tmp, "aicrew.db")
        subprocess.run(["go", "run", "./e2e/pilotsim/cmd/simstore", cls.db_path], cwd=ROOT, check=True)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def test_every_query_prepares(self):
        db = sqlite3.connect(self.db_path)
        self.addCleanup(db.close)
        seen = 0
        for name in sorted(os.listdir(HERE)):
            if not name.endswith(".py") or name.endswith("_test.py"):
                continue
            for line, sql in queries(os.path.join(HERE, name)):
                seen += 1
                with self.subTest(file=name, line=line):
                    try:
                        db.execute("EXPLAIN " + sql, [None] * sql.count("?"))
                    except sqlite3.Error as e:
                        self.fail("%s:%d: %s" % (name, line, e))
        self.assertGreater(seen, 40, "the scan found too few queries: %d" % seen)

    def test_a_wrong_column_fails(self):
        db = sqlite3.connect(self.db_path)
        self.addCleanup(db.close)
        with self.assertRaises(sqlite3.OperationalError):
            db.execute("EXPLAIN SELECT id FROM escalations WHERE category = 'merge'")


if __name__ == "__main__":
    unittest.main()
