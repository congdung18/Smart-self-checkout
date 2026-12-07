# Smart Self-Checkout · Frontend

Ứng dụng Expo cho người mua ở Phase 1. Dùng Node.js 24 như CI, chạy `npm ci` trong `frontend/` và khởi động PostgreSQL cùng Go API theo [README ở gốc repo](../README.md).

Dùng một file `.env` ở gốc repo, theo mẫu [`.env.example`](../.env.example). `EXPO_PUBLIC_API_URL` phải truy cập được từ thiết bị và kết thúc bằng `/api/v1`. Để trống `EXPO_PUBLIC_STORE_ID` để dùng cửa hàng mặc định của backend. Các biến `EXPO_PUBLIC_*` được ứng dụng đọc là giá trị công khai. Giữ khóa ký và mật khẩu trong các biến riêng của backend. Biến truyền qua terminal được ưu tiên hơn giá trị trong `.env`. Khởi động lại tiến trình liên quan sau khi sửa cấu hình.

App lưu phiên mua sắm trên thiết bị. Giá đơn vị, thành tiền, tổng tiền, VietQR và trạng thái đều lấy từ API. Khi đơn hết hạn hoặc bị hủy, **Trở lại giỏ hàng** tạo giỏ mới, thêm lại số lượng đã chọn và hiển thị giá hiện tại do backend trả về. **Bắt đầu với giỏ trống** cho phép tiếp tục khi sản phẩm cũ không còn bán.

## Kết nối khi kiểm thử

| Nơi chạy | Cấu hình trong `.env` ở gốc | Thao tác trong `frontend/` |
| --- | --- | --- |
| Web cùng máy | `EXPO_PUBLIC_API_URL=http://localhost:8080/api/v1` và `CORS_ORIGINS=http://localhost:8081,http://127.0.0.1:8081` | Chạy `npm run web` và mở `http://localhost:8081`. |
| Android qua USB hoặc ADB | `EXPO_PUBLIC_API_URL=http://localhost:8080/api/v1` | Kiểm tra `adb devices`. Chạy `adb reverse tcp:8080 tcp:8080` và `adb reverse tcp:8081 tcp:8081`, rồi `npm start -- --localhost`. Nhấn `a` để mở trên thiết bị đã kết nối. |
| Expo Go trên điện thoại cùng Wi-Fi | `EXPO_PUBLIC_API_URL=http://<IP-LAN-của-máy-chạy-API>:8080/api/v1` | Chạy `npm start` và dùng Expo Go tương thích SDK 58 để mở QR. Mở `http://<IP-LAN-của-máy-chạy-API>:8080/health` trên điện thoại để kiểm tra kết nối. |

Đổi cổng trong các lệnh nếu tiến trình dùng cổng khác. Với thiết bị qua Wi-Fi, firewall trên máy cần cho mạng nội bộ truy cập cổng Go API và Metro. Để thử camera bằng trình duyệt trên điện thoại, dùng HTTPS cho web và API rồi thêm origin web vào `CORS_ORIGINS`. Expo Go phù hợp để thử camera trên Wi-Fi cục bộ.

Trên iPhone, đăng nhập cùng tài khoản Expo trong Expo Go và Expo CLI. Khi máy và điện thoại khác mạng, chạy `npm start -- --tunnel` để mở Metro từ xa và đặt `EXPO_PUBLIC_API_URL` thành URL HTTPS của API thử nghiệm mà điện thoại truy cập được. [Hướng dẫn kết nối Expo Go](https://docs.expo.dev/get-started/start-developing/)

## Kịch bản Phase 1

1. Dùng database thử có seed, cấu hình VietQR demo như [job `qa-verify`](../.github/workflows/ci.yml), và tạo hai khóa ký cục bộ bằng `openssl rand -hex 32` cho `WEBHOOK_HMAC_SECRET` và `EXIT_QR_SIGNING_SECRET`. Bật `EXPO_PUBLIC_DEMO_PAYMENT=true` để thử thanh toán qua Go API mà không tải ảnh VietQR hoặc mở app ngân hàng. Chạy API demo trong môi trường thử nghiệm.
2. Mở giỏ mới, nhập một mã không có để kiểm tra lỗi, rồi nhập mã seed `89345601`. Tăng số lượng lên 2, đối chiếu tổng tiền và thử xóa sản phẩm. Để thử camera, in mã EAN-8 `89345603` hoặc EAN-13 `8934588012112` / `8934803027402` (Bánh que Akiko) từ danh mục seed. Mã `89345601` có số kiểm tra EAN-8 sai nên dùng cho ô nhập tay. Trên điện thoại, kiểm tra âm báo, rung và tránh thêm trùng trong 500 ms.
3. Thanh toán và kiểm tra trạng thái chờ. Reload app để kiểm tra khôi phục đơn. Chọn **Mô phỏng thanh toán** và kiểm tra QR ra cổng.
4. Với đơn khác, chọn **Hủy thanh toán** hoặc đợi hết TTL. Chọn **Trở lại giỏ hàng** và kiểm tra giỏ mới có đúng số lượng. Sau đó checkout lại.
5. Để thử VietQR và app ngân hàng, chuyển sang cấu hình của môi trường tích hợp và đặt `EXPO_PUBLIC_DEMO_PAYMENT=false`. Đặt `EXPO_PUBLIC_BANK_SCHEMES` theo scheme backend trả về, ví dụ `vietqr`, và dùng thiết bị có app hỗ trợ scheme đó. Liên kết HTTPS được hỗ trợ sẵn.

Chạy `npm run typecheck`, `npm run lint` và `npm test` trước khi gửi PR. Chạy bộ QA live theo workflow với database riêng vì bộ test xóa dữ liệu giỏ và đơn trong database đích.

Để chạy luồng Maestro, mở giỏ hàng trong bản phát triển có bật mô phỏng và kết nối API demo, rồi chạy `maestro test -e APP_ID="$APP_ID" -e PRODUCT_BARCODE="$PRODUCT_BARCODE" .maestro/checkout.yaml` với mã ứng dụng đang mở và một mã vạch có trong danh mục. Luồng này dùng ô nhập mã để kiểm tra giao diện độc lập với camera.
