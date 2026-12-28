"""python3 -m shop prints the receipt for a sample order."""

from .cart import Cart
from .receipt import receipt


def main() -> None:
    cart = Cart(tax_rate=0.08)
    cart.add("Coffee beans", 1450)
    cart.add("Paper filters", 399, quantity=2)
    cart.add("Coffee beans", 1450)
    print(receipt(cart))


if __name__ == "__main__":
    main()
