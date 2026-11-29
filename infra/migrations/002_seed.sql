INSERT INTO products (barcode, name, price, stock, image_url) VALUES
('89345601', 'Coca-Cola Can 330ml', 10000, 50, 'https://placehold.co/300x300?text=Coca-Cola'),
('89345602', 'Aquafina Water 500ml', 5000, 100, 'https://placehold.co/300x300?text=Aquafina'),
('89345603', 'Oishi Crab Snack 40g', 7000, 40, 'https://placehold.co/300x300?text=Oishi'),
('89345604', 'Milo UHT Milk 180ml', 8000, 60, 'https://placehold.co/300x300?text=Milo'),
('89345605', 'Hao Hao Noodles 75g', 4500, 120, 'https://placehold.co/300x300?text=HaoHao')
ON CONFLICT (barcode) DO NOTHING;
