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

## Kiểm tra tại cổng ra trên Expo Web

Chỉ bật simulator trong môi trường phát triển. Áp dụng migration 004, đặt `ENABLE_EXIT_SIMULATOR=true` và `EXPO_PUBLIC_ENABLE_EXIT_SIMULATOR=true` trong `.env` ở gốc repo. Nếu muốn mô phỏng thanh toán, bật riêng cả `ENABLE_DEMO_PAYMENT=true` và `EXPO_PUBLIC_DEMO_PAYMENT=true`. Khởi động lại Go API và Expo Web. Dùng localhost hoặc HTTPS để trình duyệt cho phép sao chép.

1. Ở tab mua hàng, thêm hai lon Coca-Cola (`89345601`) và một chai Aquafina (`89345602`). Thanh toán rồi chọn **Sao chép Exit QR**.
2. Mở `/exit-simulator` trong tab thứ hai, dán mã và xác thực. Đặt một lon Coca-Cola, một chai Aquafina và một gói Oishi (`89345603`) lên băng chuyền. Chọn **Mô phỏng lỗi đọc** ở món thứ hai rồi bắt đầu.
3. Khi băng chuyền dừng, chọn **Đặt lại và quét tiếp**. Cổng phải đóng vì thiếu một lon Coca-Cola và có thêm một gói Oishi.
4. Chọn **Quét lại hàng hóa**. Đặt lại toàn bộ hàng theo thứ tự Aquafina, Coca-Cola, Coca-Cola rồi chạy. Cổng mở một lần. Tải lại trang chỉ hiện xác nhận. Chọn **Khách tiếp theo** và thử lại mã cũ để kiểm tra thông báo đơn đã qua cổng.

Chạy cùng phiên bản Go API và Expo Web để trình duyệt đọc được header `X-Exit-Max-Scan-Items` khi xác thực và bắt đầu quét. API lấy số lớn hơn giữa `EXIT_MAX_SCAN_ITEMS` và tổng số món đã mua. Mỗi món tính riêng, kể cả mã trùng. Nếu giới hạn giảm trong khi quét, xóa bớt món trên băng chuyền rồi bắt đầu lượt mới. Máy chủ quyết định thời hạn QR.

Nên triển khai Go API trước Expo Web. Nếu phiên bản cũ chưa trả `X-Exit-Server-Time` khi xác thực, tab vẫn nhận hóa đơn và dùng giờ của lượt `start` đầu tiên. Trong trường hợp này, trước lượt quét đầu chỉ máy chủ kiểm tra được hạn. Header có giá trị sai định dạng vẫn bị từ chối. Khi bắt đầu quét, trình duyệt tính thời lượng bằng `finish_by` trừ `X-Exit-Scan-Started-At`, sau đó dùng `performance.now()` để trừ thời gian đã trôi qua từ lúc gửi yêu cầu, kể cả khi tạm dừng. Nếu thiếu mốc bắt đầu hoặc thời lượng không hợp lệ, băng chuyền chưa chạy và người dùng có thể thử lại.

Nếu một sản phẩm có mã hoặc tên không hợp lệ, danh mục vẫn hiển thị các sản phẩm còn lại. Mã có dạng Exit QR nhưng ngày không tồn tại vẫn được coi là mã hàng nếu thỏa các điều kiện khác.

Tab kiểm tra chỉ giữ mã ra cổng trong bộ nhớ. Khi chưa nhận được kết quả, tải lại đúng tab để gửi lại lượt quét đã lưu. Ứng dụng đối chiếu `order_id` đã lưu trước khi hiển thị kết quả. Nếu API tạm tắt (404) hoặc giới hạn tần suất (429), chọn **Thử xác minh lại** khi dịch vụ sẵn sàng.

Nếu sau khi tải lại, máy chủ báo vượt số món, dán lại mã của cùng hóa đơn để chỉnh lô vừa quét. Danh sách chờ chỉnh sửa chỉ còn trong bộ nhớ của trang. Phiên chờ của phiên bản cũ thiếu `order_id` cần xác thực lại.

Khi hàng hóa sai lệch, tab chỉ lưu trạng thái `RESCAN` và `order_id`. Lần `preview` đầu tiên trả giờ PostgreSQL trong header `X-Exit-Server-Time`. Trình duyệt dùng `performance.now()` lúc gửi và nhận để tính khoảng thời gian QR có thể hết hạn. Mốc `X-Exit-Scan-Started-At` thu hẹp khoảng này. Vì `finish` có thể trả lại kết quả đã lưu, `checked_at` chỉ giúp xác định thời điểm hết hạn muộn nhất.

Khi chọn **Quét lại hàng hóa**, nếu máy chủ hỗ trợ `HEAD /exit-simulator/verify`, tab dùng token lượt quét để kiểm tra hóa đơn còn hạn và chưa qua cổng. Cả lần gửi lại `finish` cũng dùng cách kiểm tra này vì kết quả sai lệch cũ vẫn được trả nguyên vẹn sau khi tab khác đã xác nhận. Yêu cầu không gửi QR, không tạo lượt mới và không gọi lại `preview`. Khi mất mạng, tab giữ kết quả sai lệch để thử lại hoặc hủy phiên.

Trong lúc tải danh mục và nạp hàng, tab kiểm tra hạn trước khi nhận món. Khi đồng hồ có thể bị tạm dừng, tab lấy lại giờ PostgreSQL qua `HEAD /exit-simulator/products`. Giờ máy khách chỉ giúp nhận biết lúc cần kiểm tra. Một lượt đã được máy chủ duyệt vẫn có thể hoàn tất sau hạn QR, trước `finish_by`.

Các tab cùng nguồn và cùng vùng lưu trữ của trình duyệt dùng một giao dịch IndexedDB để thông báo mở cổng duy nhất cho mỗi `attempt_id`. Cơ sở dữ liệu này chỉ giữ mã lượt đã thông báo. Nếu tab khác đã nhận cùng kết quả thì tab hiện tại chỉ hiển thị xác nhận. Khi thao tác lưu thất bại, kiểm tra quyền lưu trữ rồi thử lại.

Sau khi tải lại trang, dán mã của cùng hóa đơn hoặc chọn **Hủy phiên** để chuyển sang đơn khác. Nếu preview xác nhận đúng hóa đơn đã qua cổng hoặc hết hạn, ứng dụng xóa phiên và cho phép nhập hóa đơn mới. Dán nhầm mã của đơn khác hoặc gặp lỗi mạng vẫn giữ phiên cũ.

Nếu mạng gián đoạn hoặc máy chủ trả lỗi 5xx, tab kiểm tra tự gửi lại yêu cầu xác minh sau 2, 4 rồi 8 giây. Khi hết lượt thử hoặc nhận phản hồi sai định dạng, cổng vẫn đóng. Chọn **Thử xác minh lại** để gửi lại đúng lượt quét. Nếu dữ liệu lưu trong tab bị hỏng, ứng dụng xóa riêng mục đó và yêu cầu dán lại mã. Khi trình duyệt chặn truy cập bộ nhớ, hãy khôi phục quyền truy cập rồi chọn **Thử lại**.
