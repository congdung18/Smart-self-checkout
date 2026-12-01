-- +goose Up
CREATE TYPE order_status AS ENUM ('PENDING', 'PAID', 'EXPIRED', 'CANCELLED');

CREATE TABLE products (
    barcode   VARCHAR(64) PRIMARY KEY,
    name      VARCHAR(255) NOT NULL,
    price     INT NOT NULL CHECK (price >= 0),
    stock     INT NOT NULL DEFAULT 0,
    image_url TEXT,
    is_active BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE carts (
    id         VARCHAR(64) PRIMARY KEY,
    store_id   VARCHAR(32) NOT NULL,
    status     VARCHAR(16) NOT NULL DEFAULT 'ACTIVE',
    created_at TIMESTAMPTZ DEFAULT NOW()
);

CREATE TABLE cart_items (
    cart_id  VARCHAR(64) REFERENCES carts(id) ON DELETE CASCADE,
    barcode  VARCHAR(64) REFERENCES products(barcode),
    quantity INT NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (cart_id, barcode)
);

CREATE TABLE orders (
    id           VARCHAR(64) PRIMARY KEY,
    cart_id      VARCHAR(64) REFERENCES carts(id),
    total_amount INT NOT NULL CHECK (total_amount >= 0),
    status       order_status NOT NULL DEFAULT 'PENDING',
    created_at   TIMESTAMPTZ DEFAULT NOW(),
    paid_at      TIMESTAMPTZ,
    expires_at   TIMESTAMPTZ NOT NULL
);

CREATE TABLE order_items (
    id           SERIAL PRIMARY KEY,
    order_id     VARCHAR(64) REFERENCES orders(id) ON DELETE CASCADE,
    barcode      VARCHAR(64) REFERENCES products(barcode),
    product_name VARCHAR(255) NOT NULL,
    unit_price   INT NOT NULL,
    quantity     INT NOT NULL CHECK (quantity > 0),
    subtotal     INT NOT NULL
);

CREATE TABLE payment_transactions (
    id             VARCHAR(64) PRIMARY KEY,
    order_id       VARCHAR(64) REFERENCES orders(id),
    provider       VARCHAR(32) NOT NULL DEFAULT 'VIETQR',
    amount         INT NOT NULL,
    reference_memo VARCHAR(64) NOT NULL,
    status         VARCHAR(16) NOT NULL,
    created_at     TIMESTAMPTZ DEFAULT NOW()
);

CREATE INDEX idx_orders_status ON orders(status);
CREATE INDEX idx_order_items_order_id ON order_items(order_id);
CREATE INDEX idx_orders_status_expires_at ON orders(status, expires_at ASC) WHERE status = 'PENDING';
CREATE INDEX idx_payment_transactions_order_id ON payment_transactions(order_id);
CREATE INDEX idx_orders_cart_id ON orders(cart_id);
