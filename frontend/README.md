# Smart Self-Checkout · Frontend

Ứng dụng Expo cho người mua ở Phase 1. Chạy lệnh trong thư mục `frontend/`.

1. Cài dependencies bằng `npm ci`.
2. Sao chép `.env.example` thành `.env.local`. Đặt `EXPO_PUBLIC_STORE_ID` và `EXPO_PUBLIC_API_URL` (bao gồm `/api/v1`) theo backend. Điện thoại thật cần truy cập được URL này. Xem hướng dẫn tunnel trong README ở gốc repo.
3. Với deep link ngân hàng dùng scheme riêng, đặt danh sách tên scheme được phép vào `EXPO_PUBLIC_BANK_SCHEMES`, phân cách bằng dấu phẩy. HTTPS được hỗ trợ sẵn.
4. Chạy `npm start` và mở trên điện thoại. Chỉ bật `EXPO_PUBLIC_DEMO_PAYMENT=true` trong bản phát triển kết nối backend demo.

App lưu phiên mua sắm trên thiết bị. API trả về giá, tổng tiền, VietQR và trạng thái thanh toán. Với mỗi dòng giỏ hàng, app đọc `barcode`, `quantity`, `name` và `price` (hoặc `product_name` và `unit_price`).

Chạy `npm run typecheck`, `npm run lint` và `npm test` trước khi gửi PR. Kiểm tra quyền camera, rung, âm thanh và mở ứng dụng ngân hàng trên điện thoại thật.

Để chạy luồng Maestro, mở giỏ hàng trong bản phát triển có bật mô phỏng và kết nối API demo, rồi chạy `maestro test -e APP_ID="$APP_ID" -e PRODUCT_BARCODE="$PRODUCT_BARCODE" .maestro/checkout.yaml` với mã ứng dụng đang mở và một mã vạch có trong danh mục. Luồng này dùng ô nhập mã để kiểm tra giao diện độc lập với camera.
