import sys
import unittest

sys.path.insert(0, "src")
from price import discount  # noqa: E402


class PriceTest(unittest.TestCase):
    def test_zero(self):
        self.assertEqual(discount(100, 0), 0)
