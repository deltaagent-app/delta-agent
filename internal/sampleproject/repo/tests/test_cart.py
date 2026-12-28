import unittest

from shop.cart import Cart


class CartTest(unittest.TestCase):
    def test_an_empty_cart_costs_nothing(self):
        self.assertEqual(Cart().total_cents(), 0)

    def test_the_subtotal_adds_every_line(self):
        cart = Cart()
        cart.add("Tea", 350)
        cart.add("Mug", 1200, quantity=2)
        self.assertEqual(cart.subtotal_cents(), 2750)

    def test_adding_an_item_again_adds_to_its_quantity(self):
        cart = Cart()
        cart.add("Tea", 350)
        cart.add("Tea", 350, quantity=2)
        self.assertEqual(cart.lines()[0].quantity, 3)
        self.assertEqual(cart.subtotal_cents(), 1050)

    def test_tax_is_charged_on_the_subtotal(self):
        cart = Cart(tax_rate=0.1)
        cart.add("Mug", 1200)
        self.assertEqual(cart.tax_cents(), 120)
        self.assertEqual(cart.total_cents(), 1320)

    def test_removing_an_item_drops_its_line(self):
        cart = Cart()
        cart.add("Tea", 350)
        cart.add("Mug", 1200)
        cart.remove("Tea")
        self.assertEqual([line.name for line in cart.lines()], ["Mug"])

    def test_a_quantity_below_one_is_refused(self):
        with self.assertRaises(ValueError):
            Cart().add("Tea", 350, quantity=0)


if __name__ == "__main__":
    unittest.main()
