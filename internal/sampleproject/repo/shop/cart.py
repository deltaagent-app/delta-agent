"""The cart: lines of items, a subtotal, tax and a total.

Prices are whole cents, so the sums never meet floating-point rounding.
"""

from __future__ import annotations

from dataclasses import dataclass


@dataclass
class Line:
    """One item in the cart and how many of it."""

    name: str
    price_cents: int
    quantity: int

    @property
    def amount_cents(self) -> int:
        return self.price_cents * self.quantity


class Cart:
    def __init__(self, tax_rate: float = 0.0) -> None:
        if tax_rate < 0:
            raise ValueError("tax_rate cannot be negative")
        self.tax_rate = tax_rate
        self._lines: dict[str, Line] = {}

    def add(self, name: str, price_cents: int, quantity: int = 1) -> None:
        """Put quantity of an item in the cart.

        Adding an item that is already in the cart adds to its quantity.
        """
        if quantity < 1:
            raise ValueError("quantity must be at least 1")
        if price_cents < 0:
            raise ValueError("price_cents cannot be negative")
        line = self._lines.get(name)
        if line is None:
            self._lines[name] = Line(name, price_cents, quantity)
        else:
            line.quantity = quantity

    def remove(self, name: str) -> None:
        """Take an item out of the cart; an item that is not there is ignored."""
        self._lines.pop(name, None)

    def lines(self) -> list[Line]:
        return list(self._lines.values())

    def subtotal_cents(self) -> int:
        return sum(line.amount_cents for line in self._lines.values())

    def tax_cents(self) -> int:
        return round(self.subtotal_cents() * self.tax_rate)

    def total_cents(self) -> int:
        # TODO: discount codes. A customer should be able to enter a code at
        # checkout that lowers the total. The rules are not decided yet: a
        # percentage or a fixed amount, tax charged before or after the
        # discount, and whether two codes can be combined.
        return self.subtotal_cents() + self.tax_cents()
