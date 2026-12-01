INSERT INTO products (barcode, name, price, stock, image_url, is_active) VALUES
-- 8-digit FMCG demo items
('89345601', 'Coca-Cola Can 330ml', 10000, 50, 'https://placehold.co/300x300?text=Coca-Cola', TRUE),
('89345602', 'Aquafina Water 500ml', 5000, 100, 'https://placehold.co/300x300?text=Aquafina', TRUE),
('89345603', 'Oishi Crab Snack 40g', 7000, 40, 'https://placehold.co/300x300?text=Oishi', TRUE),
('89345604', 'Milo UHT Milk 180ml', 8000, 60, 'https://placehold.co/300x300?text=Milo', TRUE),
('89345605', 'Hao Hao Noodles 75g', 4500, 120, 'https://placehold.co/300x300?text=HaoHao', TRUE),
-- 13-digit EAN-13 FMCG demo items
('8934588012112', 'Trà Xanh Không Độ 455ml', 10000, 100, 'https://example.com/tra-xanh.jpg', TRUE),
('8935001701111', 'Nước Ngọt Coca Cola 320ml', 11000, 150, 'https://example.com/coca.jpg', TRUE),
('8934563138164', 'Snack Khoai Tây O''Star Kim Chi 63g', 15000, 80, 'https://example.com/ostar.jpg', TRUE),
('8934563188169', 'Mì Hảo Hảo Tôm Chua Cay 75g', 4500, 200, 'https://example.com/hao-hao.jpg', TRUE),
('8936036010021', 'Nước Khoáng Lavie 500ml', 6000, 120, 'https://example.com/lavie.jpg', TRUE)
ON CONFLICT (barcode) DO NOTHING;
