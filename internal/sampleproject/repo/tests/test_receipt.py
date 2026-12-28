import unittest

from shop.cart import Cart
from shop.receipt import format_cents, receipt


class ReceiptTest(unittest.TestCase):
    def test_amounts_are_written_as_units_and_cents(self):
        self.assertEqual(format_cents(0), "0.00")
        self.assertEqual(format_cents(5), "0.05")
        self.assertEqual(format_cents(12345), "123.45")
        self.assertEqual(format_cents(-250), "-2.50")

    def test_the_receipt_ends_with_the_total(self):
        cart = Cart()
        cart.add("Tea", 350)
        last = receipt(cart).splitlines()[-1]
        self.assertTrue(last.startswith("Total"))
        self.assertTrue(last.endswith("3.50"))


if __name__ == "__main__":
    unittest.main()
