-- The ERP table the invoice workflow fills (one row per invoice line).
CREATE TABLE IF NOT EXISTS invoice_lines (
    invoice_no  text        NOT NULL,
    line        integer     NOT NULL,
    supplier    text        NOT NULL, -- the sender's address
    sku         text        NOT NULL,
    description text        NOT NULL,
    qty         numeric     NOT NULL,
    unit_price  numeric     NOT NULL,
    received_at timestamptz NOT NULL,
    PRIMARY KEY (supplier, invoice_no, line) -- invoice numbers are unique per supplier only
);
