# Sample shop

A practice project Platform made so you can try it out. It is nobody's real
code: let agents change it, break it and fix it.

It is a tiny shop in Python with no dependencies: a cart that adds up prices
in cents, charges tax and prints a receipt.

```sh
python3 -m shop        # print the receipt for a sample order
python3 -m unittest    # run the tests
```

Two things are left for agents to do:

- One test fails: adding an item that is already in the cart should add to
  its quantity, and the receipt shows the wrong count too.
- `shop/cart.py` has a TODO: discount codes. Its rules are not decided yet.

Platform keeps this folder in its own data directory, away from your
repositories. When you are done with it, archive the project.
