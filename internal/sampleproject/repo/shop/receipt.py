"""Printing a cart as a receipt."""

from __future__ import annotations

from .cart import Cart

WIDTH = 35


def format_cents(cents: int) -> str:
    """Write an amount in cents as units and cents: 12345 is "123.45"."""
    sign = "-" if cents < 0 else ""
    cents = abs(cents)
    return f"{sign}{cents // 100}.{cents % 100:02d}"


def receipt(cart: Cart) -> str:
    """One row per line, then the subtotal, the tax and the total."""
    rows = [
        f"{line.quantity:>2} x {line.name:<20}{format_cents(line.amount_cents):>10}"
        for line in cart.lines()
    ]
    rows.append("-" * WIDTH)
    for label, cents in (
        ("Subtotal", cart.subtotal_cents()),
        ("Tax", cart.tax_cents()),
        ("Total", cart.total_cents()),
    ):
        rows.append(f"{label:<25}{format_cents(cents):>10}")
    return "\n".join(rows)
