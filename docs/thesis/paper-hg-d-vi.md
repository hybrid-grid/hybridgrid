# Hybrid-Grid: Biên dịch phân tán với lập lịch thích nghi khi worker chậm đi mà không báo trước

**Lê Đức Hiếuᵃ˒\*, Nguyễn Trung Kiênᵃ, Lương Tuấn Anhᵃ, Nguyễn Trọng Khánhᵃ**

ᵃ *Học viện Công nghệ Bưu chính Viễn thông, Hà Nội, Việt Nam*

\* *Tác giả liên hệ:* leduchieu101@gmail.com

---

## Tóm tắt

Bài báo trình bày Hybrid-Grid, một hệ thống biên dịch phân tán mã nguồn mở cho C/C++, và **HG-LinUCB-D**, bộ lập lịch học trực tuyến nằm ở trung tâm hệ thống. Quá trình xây dựng hệ thống cho chúng tôi thấy phần khó của biên dịch phân tán là quyết định gửi mỗi đơn vị dịch tới worker nào — và quyết định ấy trở nên khó khi năng lực mà một worker khai báo không còn phản ánh tốc độ thực của nó, như khi chủ của một máy trạm bắt đầu render video hay build một dự án riêng. HG-LinUCB-D mở rộng bộ lập lịch contextual bandit của chúng tôi bằng **cơ chế quên theo hàm mũ riêng cho từng worker**, để mô hình của mỗi worker được chi phối bởi các kết quả biên dịch gần đây. Chúng tôi đánh giá trên abseil-cpp với năm worker Docker không đồng nhất, ba tác vụ đồng thời, và hai worker âm thầm mất CPU cho tải nền. Với cài đặt được đóng băng trước khi đo, HG-LinUCB-D với hệ số chiết khấu γ = 0,80 giảm thời gian build thứ hai 21,7% so với LeastLoaded, 29,9% so với SED và 9,0% so với γ = 0,98 trên 15 khối, và 30,7%, 30,3%, 11,0% trên 10 khối của một kịch bản giữ lại một phần, nhanh hơn cả ba đối thủ ở mọi khối (p hiệu chỉnh Holm ≤ 0,0078). Nhật ký dispatch cho thấy mức phân bổ tới worker suy giảm thấp hơn: với HG-LinUCB-D, chúng nhận trung vị 2,6–3,3% tác vụ build 2, so với 24–26% của LeastLoaded và 34–39% của SED. Kịch bản được xác định qua các thí nghiệm khám phá, và kết luận của chúng tôi chỉ áp dụng cho kịch bản này.

**Từ khóa:** biên dịch phân tán; lập lịch tác vụ; contextual bandit; bandit không dừng; cụm không đồng nhất; nhiễu hiệu năng

---

## 1. Giới thiệu

Biên dịch phân tán là thực tế hằng ngày của kỹ nghệ phần mềm hiện đại. Các dự án C/C++ lớn như LLVM, Chromium hay nhân Linux có hàng chục nghìn đơn vị dịch; một lần build sạch trên một máy có thể mất hàng giờ. Các hệ như distcc [15], Bazel Remote Build Execution hay Incredibuild giải quyết điều này bằng cách chuyển tác vụ biên dịch sang một nhóm worker từ xa. Nhóm worker ấy vốn *không đồng nhất* — máy trạm của lập trình viên, máy chủ CI Linux, node trên đám mây, máy build chuyên dụng — và, trong bối cảnh bài báo này quan tâm, nó còn *dùng chung*: các máy trạm cho build mượn lõi CPU thuộc về những người vẫn đang làm việc trên chính chúng.

Khi xây dựng Hybrid-Grid, hệ biên dịch phân tán được trình bày trong bài báo này, chúng tôi nhận ra các thành phần thường được coi là khó — gửi mã đã tiền xử lý, cache theo nội dung, phát hiện worker, cô lập lỗi — đều có lời giải kỹ thuật đã rõ ràng và, một khi cài đặt xong, chạy ổn định. Thành phần thực sự khó là **bộ lập lịch**: hàm quyết định mỗi đơn vị dịch đi tới worker nào. Gán tác vụ cho các máy không đồng nhất là bài toán NP-khó $R||C_{\max}$ [1], phải giải trực tuyến khi tác vụ tới [2], và thời gian biên dịch có đuôi nặng — trên các cụm của chúng tôi, tỉ số P99/P50 lên tới 26 lần.

Câu trả lời đầu tiên của chúng tôi là **HG-LinUCB**, một bộ lập lịch contextual bandit học từ kết quả biên dịch ngay trên hệ thống đang chạy, không cần mô phỏng hay huấn luyện ngoại tuyến. Theo một giao thức khối ghép cặp, nó thắng rõ LinUCB thuần và Power-of-Two-Choices, nhưng **không** xác lập được lợi thế so với LeastLoaded, heuristic chọn worker đang chạy ít tác vụ nhất. Tái dựng trạng thái cụm tại từng lần dispatch cho một bức tranh nhất quán: ở `-j5` trên cụm ổn định đó, mọi lần dispatch đều có sẵn một worker rảnh, LeastLoaded và HG-LinUCB gần như luôn chọn worker rảnh, và hai bộ lập lịch có thời gian build gần nhau.

Kết quả ấy làm câu hỏi sắc hơn chứ không khép lại nó. **Một worker rảnh chưa chắc là một worker hiệu quả.** LeastLoaded và các quy tắc theo năng lực quyết định dựa trên số tác vụ worker đang chạy và năng lực nó khai báo. Khi một đồng nghiệp bắt đầu render video trên máy trạm đứng sau worker 4, số lõi khai báo và giới hạn slot của nó vẫn giữ nguyên; LeastLoaded và SED chỉ phản ứng gián tiếp, khi các lần biên dịch chậm hơn giữ slot của nó bận lâu hơn, và chúng không thể phân biệt hai worker cùng rảnh bằng tốc độ biên dịch gần đây. Thời gian biên dịch lại chính là thứ mà một bộ lập lịch học được quan sát.

Bộ học phản ứng nhanh đến đâu tùy vào trí nhớ của nó dài đến đâu. Giữ lại mọi kết quả cũ khiến các quan sát ban đầu có ảnh hưởng kéo dài, nên một worker nhanh suốt phần lớn phiên vẫn trông nhanh một thời gian sau khi đã chậm đi. **HG-LinUCB-D** giữ nguyên mọi thứ giúp HG-LinUCB hoạt động — mô hình ngữ cảnh riêng cho từng worker, warm-start thụ động, phạt tải tức thời — và bổ sung cơ chế quên theo hàm mũ riêng cho từng worker. Với hệ số chiết khấu γ = 0,80, ba kết quả gần nhất của một worker chiếm khoảng một nửa tổng trọng số quan sát trong mô hình của nó.

Bài báo đánh giá thiết kế này trong đúng kịch bản đã thúc đẩy nó: một cụm vẫn còn dư năng lực, trong đó một số worker âm thầm chậm đi. Kịch bản được xác định, và γ được chọn, qua các thí nghiệm khám phá; sau đó chúng tôi đóng băng cài đặt và kế hoạch phân tích trước khi thu dữ liệu được báo cáo ở đây. Qua 15 khối của kịch bản chính và 10 khối của kịch bản thứ hai với cặp worker suy giảm và thời điểm bắt đầu khác, HG-LinUCB-D hoàn thành build được đo nhanh hơn LeastLoaded, SED và biến thể trí nhớ dài của chính nó ở mọi khối, nhanh hơn hai heuristic 21,7–30,7%.

Các đóng góp cụ thể:

- **C1. Hybrid-Grid** (Mục 3): một hệ biên dịch phân tán hoàn chỉnh viết bằng Go — chặn lời gọi trình biên dịch, xét điều kiện worker, đường dispatch tuần tự hóa, phản hồi kết quả thực thi và nhật ký mức tác vụ — kết nối qua một giao diện lập lịch chung cho cả heuristic lẫn bộ lập lịch học.
- **C2. HG-LinUCB-D** (Mục 5 và 7): bộ lập lịch được thiết kế quanh phản hồi trễ và thay đổi, kết hợp mô hình ngữ cảnh riêng cho từng worker, warm-start học thụ động, phạt tải tức thời và chiết khấu theo hàm mũ riêng cho từng worker. Chúng tôi đặc tả phép cập nhật đúng như cài đặt, cùng chi phí tính toán, và không khẳng định bảo đảm regret mới nào.
- **C3. Năng lực trống và năng lực thực** (Mục 4 và 6): từ kết quả trước đây trên cụm ổn định, chúng tôi đặc trưng hóa một điều kiện mà ở đó việc chọn worker có ý nghĩa vượt quá việc chọn một worker rảnh — một worker có thể còn slot trống trong khi tốc độ thực thi kém — và phát biểu nó thành một bài toán lập lịch.
- **C4. Bằng chứng đóng băng, theo khối** (Mục 8): bốn bộ lập lịch được trình bày, 15 khối của kịch bản chính và 10 khối của kịch bản giữ lại một phần, thứ tự theo hình vuông Latin, kiểm định ghép cặp với hiệu chỉnh Holm.
- **C5. Bằng chứng cơ chế từ nhật ký** (Mục 8.4): từ giá trị học được, số hạng khuyến khích khám phá và mức phạt tải của từng worker ứng viên, chúng tôi nối những gì bộ học ước lượng về mỗi worker với cách phân bổ mà nó tạo ra.

Mục 2 điểm lại các công trình liên quan. Mục 3 mô tả Hybrid-Grid và Mục 4 phát biểu bài toán lập lịch. Mục 5 trình bày HG-LinUCB, Mục 6 kết quả trên cụm ổn định và câu hỏi chúng đặt ra, Mục 7 trình bày HG-LinUCB-D. Mục 8 đánh giá, Mục 9 thảo luận phát hiện và giới hạn, Mục 10 kết luận.

## 2. Công trình liên quan

### 2.1. Lập lịch heuristic trên máy không đồng nhất

Lenstra, Shmoys và Tardos [1] chứng minh $R||C_{\max}$ là NP-khó với cận dưới xấp xỉ $3/2$ và đưa ra thuật toán tỉ số $2$; khoảng trống này vẫn còn mở sau hơn 35 năm. Trong thực tế, Power-of-Two-Choices [3] là heuristic nổi bật: lấy ngẫu nhiên hai máy chủ và chọn máy ít tải hơn giảm tải cực đại từ $\Theta(\log m / \log\log m)$ xuống $\Theta(\log\log m)$ trên cụm đồng nhất gồm $m$ máy chủ. Sparrow [4] mở rộng P2C bằng late binding cho lập lịch phi tập trung độ trễ thấp. HEFT [5] xếp hạng tác vụ DAG theo upward rank và gán theo thời điểm hoàn thành sớm nhất, dựa trên ước lượng chi phí của từng tác vụ trên từng máy. Các quy tắc shortest-expected-delay, mà SED trong Mục 8 là một đại diện, cân độ dài hàng đợi theo năng lực khai báo. Các quy tắc theo độ dài hàng đợi và theo năng lực không có ước lượng tường minh về tốc độ hiện tại của máy; khi tốc độ ấy lệch khỏi những gì máy khai báo, chúng chỉ nhận ra qua tác dụng phụ là tác vụ chậm nằm trong hàng đợi lâu hơn.

### 2.2. Multi-armed bandit và contextual bandit

Khung bandit cổ điển được trình bày có hệ thống trong Sutton và Barto [6]; UCB1 [16] đưa nguyên tắc lạc quan trước bất định vào việc chọn arm, còn Slivkins [7] và Lattimore–Szepesvári [8] hệ thống hóa lý thuyết regret. LinUCB [9] mở rộng sang bối cảnh có ngữ cảnh: mỗi arm $a$ giữ các thống kê hồi quy ridge $(A_a, b_a)$ trên ngữ cảnh $x$ có $d$ chiều, với ước lượng $\hat\theta_a = A_a^{-1} b_a$, và được chấm điểm bằng $\hat{\theta}_a^\top x + \alpha\sqrt{x^\top A_a^{-1} x}$, trong đó $\alpha$ là trọng số khám phá. Cận regret $\tilde{O}(\sqrt{Hd})$ sau $H$ vòng được chứng minh cho biến thể SupLinUCB [10]; cận này không áp dụng trực tiếp cho thuật toán LinUCB cơ bản (Algorithm 1 của [9]) mà các hệ thống thực, kể cả của chúng tôi, cài đặt.

### 2.3. Bandit biết quên, và chọn máy theo độ trễ

Khi phân phối phần thưởng thay đổi theo thời gian, bộ học coi mọi lịch sử như nhau sẽ thích nghi chậm. Garivier và Moulines [23] phân tích hai cách khắc phục cho trường hợp nhiều arm: chiết khấu phần thưởng cũ theo cấp số nhân (D-UCB) và chỉ giữ một cửa sổ trượt (SW-UCB). Với bandit tuyến tính, Russac, Vernade và Cappé [24] đề xuất D-LinUCB, một ước lượng bình phương tối thiểu có trọng số giảm dần theo hàm mũ, đồng hồ theo vòng và độ rộng tin cậy được suy ra riêng cho cách đánh trọng số đó; Cheung, Simchi-Levi và Zhu [25] nghiên cứu phiên bản cửa sổ trượt tương ứng. HG-LinUCB-D mượn cách đánh trọng số theo hàm mũ nhưng không mượn đồng hồ lẫn phân tích độ tin cậy (Mục 7), nên không bảo đảm nào trong số này chuyển sang nó.

Một hướng khác học độ trễ của endpoint để cân bằng tải trong các hệ phục vụ. Peak EWMA, dùng trong Linkerd và Tower [26, 27], chấm điểm một endpoint bằng ước lượng độ trễ suy giảm dần nhân với (số yêu cầu đang chờ + 1), còn C3 [28] kết hợp thời gian phục vụ do máy chủ báo về với phản hồi hàng đợi để xếp hạng bản sao trong một kho dữ liệu. Các hệ này cho thấy kết hợp độ trễ quan sát được với khối lượng việc đang chờ là một ý tưởng đúng. Đóng góp của chúng tôi không phải ý tưởng học tốc độ của máy chủ, mà là thiết kế, tích hợp và đánh giá nó cho bài toán dispatch biên dịch, nơi các tác vụ khác nhau nhiều về kích thước, phản hồi bị trễ đúng bằng thời gian biên dịch đang cần học, và bộ học phải cùng tồn tại với quy tắc nhận việc theo slot.

Các kỹ thuật giảm straggler trong framework xử lý song song dữ liệu — LATE [29] và Mantri [30] — xử lý máy chậm bằng cách chạy lại theo kiểu đầu cơ hoặc dời các tác vụ đang chạy. HG-LinUCB-D can thiệp sớm hơn và khiêm tốn hơn: nó thay đổi nơi tác vụ *tiếp theo* được gửi tới và không bao giờ nhân đôi công việc.

### 2.4. Học máy cho lập lịch hệ thống

Decima [12] dùng mạng nơ-ron đồ thị với REINFORCE để lập lịch job Spark, còn DeepRM [11] áp dụng policy gradient cho quản lý tài nguyên; cả hai huấn luyện qua nhiều episode trong mô phỏng trước khi triển khai. Quasar [13] dùng lọc cộng tác để dự đoán hiệu năng job trên từng loại máy, còn Resource Central [14] dự đoán hành vi VM bằng mô hình ngoại tuyến ở quy mô sản xuất. Khoảng trống mà công trình này nhắm tới là *học trực tuyến, không cần mô phỏng, áp dụng cho biên dịch phân tán*, được đánh giá trên một hệ thống thực đang chạy.

### 2.5. Các hệ build phân tán

Cache trình biên dịch và thực thi từ xa giải quyết các phần khác nhau của đường build. ccache tái sử dụng kết quả biên dịch, còn distcc [15] phân phối việc biên dịch theo danh sách máy và giới hạn đồng thời được cấu hình. Buildbarn [22] học kết quả theo lớp kích thước của từng action qua các lần build, phục vụ việc dự đoán lớp tài nguyên chứ không phải chọn worker. Đánh giá của chúng tôi chỉ xét việc chọn worker bên trong Hybrid-Grid; nó không so sánh các dịch vụ build sản xuất hay chính sách lập lịch của chúng.

## 3. Hệ thống Hybrid-Grid

### 3.1. Kiến trúc

Hệ thống gồm ba thành phần giao tiếp qua gRPC trên HTTP/2 (TLS/mTLS tùy chọn), bố trí như Hình 1:

- **`hgbuild` (CLI):** thay thế trực tiếp gcc/clang, đồng thời bọc `make`/`ninja`. Nó tiền xử lý mã nguồn tại chỗ, băm kết quả bằng xxhash để tra cache, gửi tác vụ tới coordinator, và có thể *quay về* biên dịch tại chỗ khi coordinator không sẵn sàng — nên một sự cố hạ tầng chỉ làm build chậm đi chứ không làm hỏng build.
- **`hg-coord` (Coordinator):** bộ điều phối trung tâm, gồm registry worker (đăng ký qua bắt tay gRPC, heartbeat 10 giây), **bộ lập lịch** (đối tượng nghiên cứu, Mục 4–8), đường dispatch tuần tự hóa (Mục 3.3), circuit breaker cho từng worker, số đo Prometheus, truy vết OpenTelemetry và dashboard thời gian thực.
- **`hg-worker` (Worker):** biên dịch trực tiếp hoặc trong Docker (biên dịch chéo qua image dockcross), giữ cache cục bộ theo nội dung, và tự quảng bá qua mDNS.

```mermaid
flowchart LR
    CLI["hgbuild (CLI)<br/>thay thế gcc/clang<br/>tiền xử lý · xxhash · quay về cục bộ"]
    subgraph COORD["hg-coord (Coordinator)"]
        direction TB
        REG["Registry<br/>bắt tay · heartbeat 10s"]
        SCH["Bộ lập lịch<br/>Select / RecordOutcome"]
        DISP["Dispatch Loop<br/>tuần tự hóa quyết định"]
        CB["Circuit Breaker<br/>cho từng worker"]
        OBS["Nhật ký tác vụ · Số đo<br/>Dashboard"]
        REG --- SCH
        SCH --- DISP
        DISP --- CB
    end
    W["hg-worker ×5<br/>trực tiếp / Docker<br/>0,5–1,1 CPU"]
    CLI -->|"① gửi tác vụ đã tiền xử lý"| COORD
    COORD -->|"② dispatch"| W
    W -->|"③ tệp đối tượng + thời gian biên dịch"| COORD
    COORD -->|"④ kết quả"| CLI
    W -.->|"quảng bá mDNS"| REG
```

**Hình 1.** Kiến trúc Hybrid-Grid. `hgbuild` gửi tác vụ đã tiền xử lý tới `hg-coord`; bộ lập lịch chọn một trong các worker đủ điều kiện; tệp đối tượng và thời gian biên dịch quay về, vừa là câu trả lời cho client vừa là tín hiệu phần thưởng cho bộ lập lịch học.

Ngoài đường C/C++ là trọng tâm của bài, hệ thống còn hỗ trợ build Flutter Android phân tán và chuyển đổi cờ GCC/Clang sang MSVC; các đường này không đi qua bộ lập lịch học và nằm ngoài phạm vi đánh giá.

### 3.2. Vòng đời một tác vụ biên dịch

Một đơn vị dịch đi qua bảy bước. `hgbuild` chặn lời gọi trình biên dịch và tiền xử lý tại chỗ (①), băm kết quả tiền xử lý cùng cờ biên dịch thành khóa cache (②), và trả về ngay nếu trúng cache (③). Nếu trượt, bộ lập lịch xếp hạng các worker tương thích, khỏe mạnh và còn slot trống (④) rồi chọn một, ghi lại ngữ cảnh mà nó dựa vào để chọn (⑤). Worker biên dịch và trả về tệp đối tượng kèm thời gian biên dịch (⑥), coordinator đưa kết quả đó về cho bộ lập lịch (⑦) và ghi một bản ghi nhật ký tác vụ.

Hai đặc điểm của vòng đời này định hình Mục 5 và 7. Thứ nhất, bộ lập lịch chỉ thấy trạng thái cụm *tại* bước ⑤, trong khi phần thưởng của quyết định đó chỉ về ở bước ⑦, sau trọn một khoảng thời gian biên dịch — tới vài giây ở phần đuôi, trong lúc đó nhiều quyết định khác đã được đưa ra. Thứ hai, một lần build là ngắn đối với một bộ học trực tuyến: workload ở Mục 8 có 152 tác vụ biên dịch mỗi build.

### 3.3. Đường dispatch của coordinator

Với `make -jJ` hoặc `ninja -jJ`, tới $J$ lời gọi `Compile()` cùng yêu cầu quyết định một lúc. Quyết định đọc trạng thái worker (`ActiveTasks`) và việc dispatch ghi lại trạng thái đó; nếu đây là hai thao tác tách rời trên các goroutine khác nhau, hai lần dispatch có thể đọc cùng một bộ đếm cũ và cùng xếp quá tải một worker. Hybrid-Grid gom việc đọc trạng thái worker, chọn worker và ghi nhận dispatch vào **một goroutine `dispatchLoop` duy nhất** (Hình 2). Mỗi lời gọi `Compile()` gửi yêu cầu vào một channel rồi chờ; bản thân channel của Go *đã là* một hàng đợi FIFO đồng bộ, nên việc chọn và đặt chỗ được tuần tự hóa so với các lần dispatch khác mà không cần thêm khóa quanh cặp thao tác này.

```mermaid
flowchart LR
    N["J lời gọi Compile()<br/>đồng thời"] --> CH["channel dispatch<br/>FIFO"]
    CH --> LOOP["dispatchLoop<br/>một goroutine"]
    subgraph INNER["bên trong vòng lặp"]
        direction TB
        F["ứng viên đủ điều kiện:<br/>tương thích ∧ khỏe ∧<br/>ActiveTasks &lt; MaxParallel"]
        SEL["Scheduler.SelectWith(ngữ cảnh)"]
        INC["registry.IncrementTasks(worker)"]
        F --> SEL --> INC
    end
    LOOP --> INNER
    INNER --> R["worker được chọn<br/>trả cho bên gọi"]
    INNER -.->|"không còn worker đủ điều kiện"| RT["thử lại ngắn, rồi<br/>hàng đợi dispatch có giới hạn"]
```

**Hình 2.** Đường dispatch tuần tự hóa. Đọc trạng thái worker, chọn worker và ghi nhận dispatch nằm trong cùng một goroutine, nên các lần dispatch đồng thời không thể đặt trùng một slot.

Mọi bộ lập lịch được đánh giá đều kiểm tra tính tương thích, sức khỏe và slot trống của worker (`ActiveTasks < MaxParallel`) trước khi xếp hạng ứng viên, nên không bộ nào có thể chọn một worker đã đầy. Cách xử lý circuit breaker tùy từng chính sách: LeastLoaded không xét breaker, còn các đường bandit và SED loại worker có breaker mở nhưng nới điều kiện này khi nếu không thì không còn ứng viên nào. Một kiểm thử hồi quy đồng thời — 5 worker với `MaxParallel = 1`, 40 lượt mỗi lượt 5 chu kỳ dispatch-và-giải phóng đồng thời, một bộ đếm nguyên tử độc lập khẳng định không worker nào vượt năng lực — chạy sạch qua 20 lần lặp. Sau tám lần chọn không thành công, gồm 700 ms chờ lùi, yêu cầu vào một hàng đợi dispatch có giới hạn nếu tính năng xếp hàng được bật và còn chỗ; nó thử lại khi có tín hiệu năng lực hoặc theo chu kỳ kiểm tra lại, và giới hạn hàng đợi, thời hạn chờ cùng việc client hủy vẫn có thể kết thúc việc chờ.

### 3.4. Khả năng quan sát và nhật ký tác vụ

Mỗi lời gọi `Compile()` hoàn tất phát ra một bản ghi JSON Lines: định danh, **ngữ cảnh worker tại thời điểm dispatch** (năng lực, số tác vụ đang chạy, giới hạn slot), kích thước mã nguồn của tác vụ, phân rã độ trễ, kết quả, và thông tin nội tại của bộ học. Khi bật cờ chẩn đoán, bản ghi còn mang, cho *mọi* worker ứng viên, giá trị ước lượng của bộ học, số hạng khuyến khích khám phá, mức phạt tải, số lần quan sát và véc-tơ ngữ cảnh tại thời điểm quyết định; phần này thêm khoảng 1–1,5 kB mỗi tác vụ. Các sự kiện tiêm lỗi — ví dụ thời điểm tải nền được xác nhận đang chạy trên một worker — được ghi vào cùng luồng, kèm bộ đếm dispatch tại thời điểm xảy ra.

Ghi trạng thái *tại thời điểm dispatch* thay vì tại thời điểm hoàn tất là một quyết định thiết kế có chủ đích. Chính nó cho phép Mục 8.4 tái dựng, từng quyết định một, bộ lập lịch đã ước lượng gì và đã chọn ra sao.

## 4. Bài toán lập lịch

**Ký hiệu.** Bảng dưới liệt kê các ký hiệu dùng ở nhiều mục; đại lượng chỉ xuất hiện ở một chỗ được định nghĩa ngay tại chỗ đó.

| Ký hiệu | Ý nghĩa | Định nghĩa ở |
|---|---|---|
| $t$, $w$, $w_t$ | tác vụ, worker ứng viên, worker được chọn cho tác vụ $t$ | Mục 4.1 |
| $\mathcal{W}$, $\mathcal{W}_t$, $m$ | tập worker, tập ứng viên đủ điều kiện cho tác vụ $t$, số worker | Mục 4.1 |
| $x_{t,w}$, $d$ | ngữ cảnh của tác vụ $t$ trên worker $w$, đóng băng lúc dispatch; số chiều $d = 12$ | Mục 4.3, Bảng 1 |
| $T_{t,w}$, $T_t$ | thời gian biên dịch tác vụ $t$ trên worker $w$; thời gian quan sát được $T_t = T_{t,w_t}$, tính bằng ms | Mục 4.1, 4.3 |
| $r_t$ | phần thưởng của tác vụ $t$ | Mục 4.3 |
| $A_w$, $b_w$, $\hat\theta_w$, $I_d$ | ma trận ridge, tổng ngữ cảnh nhân phần thưởng và ước lượng hệ số của worker $w$; ma trận đơn vị $d \times d$ | Mục 5.1 |
| $Q_t(w)$ | điểm chọn worker $w$ cho tác vụ $t$ | Mục 5.2 |
| $\text{LoadRatio}_{t,w}$ | tỉ lệ slot của worker $w$ đang bận khi chấm điểm cho tác vụ $t$ | Mục 5.2, Bảng 1 |
| $\alpha$, $\lambda$, $N$ | trọng số khám phá, trọng số phạt tải, độ dài warm-start (số quyết định) | Mục 5.2 |
| $\gamma$ | hệ số chiết khấu riêng cho từng worker | Mục 7.1 |
| $n$; $x_{w,n}$, $r_{w,n}$ | chỉ số các lần cập nhật mô hình đã được chấp nhận của worker $w$; ngữ cảnh và phần thưởng của lần cập nhật thứ $n$ | Mục 7.1 |
| $D$ | bộ đếm quyết định của bộ lập lịch | Thuật toán 1 |
| $J$ | mức song song của công cụ build (`-jJ`) | Mục 3.3 |
| $k$ | vị trí dispatch tính từ thời điểm bắt đầu suy giảm | Mục 8.4 |

### 4.1. Phát biểu

Cho tập worker không đồng nhất $\mathcal{W} = \{1,\dots,m\}$ và một luồng tác vụ biên dịch được công cụ build giải phóng khi các phụ thuộc hoàn tất, tác vụ $t$ có thời gian biên dịch $T_{t,w}$ phụ thuộc vào worker $w$ được gán và vào những gì worker đó đang chạy, không biết trước và chỉ quan sát được sau khi hoàn tất. Bộ lập lịch phải chọn một worker $w_t \in \mathcal{W}_t$ khi tác vụ $t$ được gửi tới, với $\mathcal{W}_t$ là tập đủ điều kiện ở Mục 3.3, và mỗi worker chạy đồng thời tối đa `MaxParallel`$_w$ tác vụ. Số đo chính của chúng tôi là thời gian chạy đầu-cuối của lệnh build, bao gồm biên dịch từ xa, tiền xử lý tại chỗ, liên kết và điều phối. Mô hình $R||C_{\max}$ cổ điển [1] là lõi trừu tượng của bài toán; nó không mô tả việc tác vụ được giải phóng theo thời gian, đồng thời theo slot hay tranh chấp bên trong một worker, mà hệ thống của chúng tôi đều có.

Cụm đánh giá có $m = 5$ worker với hạn mức CPU 0,5 / 0,6 / 0,8 / 1,0 / 1,1 lõi và `MaxParallel` 1 / 2 / 2 / 2 / 3, tổng 10 slot và **chênh lệch năng lực 2,2 lần** giữa worker mạnh nhất và yếu nhất.

### 4.2. Vì sao chọn contextual bandit

**Mỗi lần biên dịch hoàn tất cho bộ lập lịch kết quả của một lựa chọn cụ thể.** Lúc dispatch, coordinator đã biết kích thước tác vụ, năng lực khai báo và tải hiện tại của từng worker; khi biên dịch xong, nó biết lựa chọn ấy mất bao lâu. Một contextual bandit nối các quan sát đó với lựa chọn kế tiếp mà không cần mô phỏng hay huấn luyện ngoại tuyến. Đây là một xấp xỉ: các tác vụ đồng thời ảnh hưởng lẫn nhau, mỗi lựa chọn làm thay đổi trạng thái mà lựa chọn sau thấy, và cải thiện từng phần thưởng riêng lẻ không nhất thiết tối thiểu hóa makespan của build. Chúng tôi dùng xấp xỉ này để nhận phản hồi ở mức tác vụ mà không phải quy thời lượng của cả build cho từng quyết định dispatch.

### 4.3. Mô hình hóa

Khi lập lịch cho tác vụ $t$, coordinator quan sát véc-tơ ngữ cảnh $x_{t,w} \in \mathbb{R}^d$ ($d = 12$, Bảng 1) cho mỗi worker đủ điều kiện $w \in \mathcal{W}_t$, chọn $w_t$, dispatch tác vụ, và khi hoàn tất nhận phần thưởng

$$r_t = -\frac{\log(1 + T_t)}{\log(1 + 120\,000)},$$

trong đó $T_t = T_{t,w_t}$ là thời lượng biên dịch thành công do worker báo về, lấy giá trị số theo mili giây, và $\log$ là logarit tự nhiên. Phép log làm giảm ảnh hưởng của các lần biên dịch dài, còn mẫu số cố định đặt một lần biên dịch hai phút ở $r_t = -1$. Tác vụ thất bại được chấm bằng cách thay $T_t$ bằng giá trị số theo mili giây của thời lượng giả định $\max(120\text{ s}, T_{\text{timeout}})$, với $T_{\text{timeout}}$ là thời hạn yêu cầu của coordinator (600 s ở Mục 8), nên worker hỏng kéo dài bị hạ giá trị mà không cần quy tắc riêng; phần thưởng của tác vụ thành công không bị cắt. Dạng phần thưởng này là một lựa chọn kỹ thuật chưa có nguồn bình duyệt trực tiếp; dạng gần nhất có động cơ lý thuyết là phần thưởng tích phân theo thời gian của Decima [12].

Giao diện `Scheduler` của hệ thống cung cấp `Select(buildType, arch, clientOS) → (Worker, error)`; giao diện mở rộng `LearningScheduler` bổ sung `SelectWithDispatchInfo`, trả về điểm và thông tin chẩn đoán của từng ứng viên để ghi nhật ký, và `RecordOutcome(workerID, reward, success, taskContext)`, trong đó ngữ cảnh tác vụ mang mã tác vụ dùng làm khóa lưu véc-tơ đặc trưng đã đóng băng của quyết định. Các heuristic chỉ cài giao diện thứ nhất và không cần sửa đổi.

### 4.4. Năng lực trống và năng lực thực

Hai baseline LeastLoaded và SED quyết định dựa trên hai loại thông tin: năng lực *trống* của worker — bao nhiêu slot đang rỗi — và năng lực *khai báo* — số lõi nó khai lúc đăng ký. LeastLoaded dùng loại thứ nhất, SED kết hợp cả hai. Không loại nào là ước lượng của năng lực **thực**: worker sẽ biên dịch tác vụ kế tiếp nhanh đến đâu.

Trên một cụm chuyên dụng và ổn định, sự phân biệt này vô hại, vì năng lực khai báo bám sát năng lực thực, sai khác chỉ ở mức nhiễu. Trên một cụm máy trạm dùng chung thì không. Một lập trình viên build dự án của mình, một kế toán mở phần mềm nặng, một biên tập viên bắt đầu render — mỗi việc đều lấy đi CPU của worker. Hạn mức đã đăng ký và giới hạn slot của worker không đổi, và bằng chứng tức thời duy nhất của thay đổi là các lần biên dịch gửi tới nó mất lâu hơn, kéo theo slot của nó bận lâu hơn.

Chúng tôi gọi một worker như vậy là **suy giảm âm thầm**. Quy tắc theo số tác vụ chỉ thấy sự suy giảm qua mức chiếm slot; quy tắc theo năng lực thậm chí có thể ưu tiên nó, vì trên giấy nó có thể là một trong những worker mạnh nhất; còn bộ học thấy nó nhanh đến mức trí nhớ của nó cho phép. Điều kiện cuối cùng ấy là chủ đề của Mục 7.

## 5. HG-LinUCB: nền tảng học

Mục này trình bày bộ lập lịch mà HG-LinUCB-D xây dựng trên đó. Mục 7 bổ sung cơ chế quên.

### 5.1. LinUCB với mô hình riêng cho từng worker

Chúng tôi ánh xạ mỗi worker thành một *arm* và dùng mô hình riêng biệt (disjoint) của Li và cộng sự [9]: mỗi worker $w$ có bộ tham số riêng, không chia sẻ với worker nào — $A_w \in \mathbb{R}^{d\times d}$ khởi tạo bằng ma trận đơn vị $I_d$, $b_w \in \mathbb{R}^d$ khởi tạo bằng $\mathbf{0}$, và ước lượng hồi quy ridge $\hat{\theta}_w = A_w^{-1} b_w$. Mô hình riêng biệt phù hợp với bài toán: các worker có môi trường thực thi riêng và có thể phản ứng khác nhau trước tranh chấp tài nguyên, nên mỗi mô hình nên học hành vi của chính worker của nó. Tính chất này quan trọng ở Mục 7: khi một worker chậm đi, chỉ mô hình của worker đó cần thay đổi.

Véc-tơ ngữ cảnh mô tả *cặp* (tác vụ, worker); Bảng 1 liệt kê bố cục. Trong đánh giá ở Mục 8 có nhiều chiều là hằng số, và chúng tôi đánh dấu chúng thay vì để bảng ngụ ý mười hai tín hiệu đang hoạt động. Hai chiều cần ghi chú riêng: đặc trưng độ trễ RPC giữ ở giá trị mặc định vì bộ đo độ trễ chưa bao giờ được nối vào bộ học, và đặc trưng kích thước mã nguồn thô bằng 0 vì workload chỉ gửi mã đã tiền xử lý. Các đặc trưng năng lực khác nhau giữa các worker nhưng là hằng số trong mô hình riêng của từng worker.

**Bảng 1.** Véc-tơ ngữ cảnh 12 chiều. Mọi đặc trưng chuẩn hóa đều bị cắt ở 1. "Thay đổi ở Mục 8" cho biết chiều đó có thay đổi giữa các quyết định của một worker trong đánh giá hay không.

| # | Đặc trưng | Nguồn | Chuẩn hóa | Thay đổi ở Mục 8 |
|---|---|---|---|---|
| 0 | bias | — | hằng số 1,0 | không |
| 1 | log kích thước mã nguồn gửi đi | tác vụ | $\log(1+s_t)/\log(1+4\,\text{MiB})$ | có |
| 2–3 | one-hot kiến trúc đích (x86_64, arm64) | tác vụ | 0/1 | không |
| 4 | năng lực CPU của worker | worker | $\log(1+c_w)/\log(1+16000)$ | chỉ giữa các worker |
| 5 | bộ nhớ worker | worker | $\log(1+B_w)/\log(1+64\,\text{GiB})$ | chỉ giữa các worker |
| 6 | kiến trúc gốc khớp kiến trúc đích | cặp | 0/1 | không |
| 7 | áp lực hàng đợi (LoadRatio) | worker, tức thời | $\text{LoadRatio}_{t,w}$ = ActiveTasks / MaxParallel | có |
| 8 | độ trễ RPC gần đây | worker, tức thời | độ trễ tính bằng ms / 100 | không (giá trị mặc định) |
| 9 | tác vụ là C++ | tác vụ | 0/1 | không |
| 10 | log kích thước mã nguồn thô | tác vụ | $\log(1+s^{\text{raw}}_t)/\log(1+1\,\text{MiB})$ | không (bằng 0) |
| 11 | tỉ lệ thành công (Laplace) | worker, lịch sử | $(n_{\text{succ}}+1)/(n_{\text{succ}}+n_{\text{fail}}+2)$ | rất ít |

$s_t$ là tổng kích thước mã nguồn gửi đi cho tác vụ $t$ (tổng số byte mã nguồn đã tiền xử lý và mã nguồn thô), còn $s^{\text{raw}}_t$ là kích thước mã nguồn thô tính bằng byte; $c_w$ là hạn mức CPU cgroup của worker $w$ tính bằng milli-core và $B_w$ là giới hạn bộ nhớ tính bằng byte; MiB và GiB ở mẫu số là số byte; $n_{\text{succ}}$ và $n_{\text{fail}}$ là bộ đếm thành công và thất bại của registry cho worker tại lúc dispatch, không phải số đếm đã chiết khấu.

### 5.2. Hai chế độ thất bại, hai cơ chế

LinUCB chuẩn bên trong Hybrid-Grid bộc lộ hai vấn đề cấu trúc, cả hai đều là hệ quả trực tiếp của vòng đời ở Mục 3.2.

**(F1) Khởi đầu lạnh trên một chân trời ngắn.** Lúc khởi tạo $\hat\theta_w = \mathbf{0}$ và điểm chỉ còn số hạng khuyến khích khám phá, nên các quyết định đầu gần như ngẫu nhiên — chấp nhận được trên hàng triệu lượt hiển thị quảng cáo, nhưng đắt trên một build 152 tác vụ. Vì vậy HG-LinUCB giao $N = 100$ quyết định đầu cho LeastLoaded trong khi **vẫn học**: nó ghi lại ngữ cảnh của từng lựa chọn được giao và cập nhật mô hình của worker được chọn khi kết quả về. Heuristic đóng vai một chính sách hành vi an toàn, rải quan sát ra mọi worker.

**(F2) Phản hồi trễ gây dồn việc.** Mô hình của một worker không đổi cho tới khi phần thưởng quay về, sau trọn một khoảng thời gian biên dịch kể từ lúc quyết định. Nếu mô hình đánh giá worker $w$ là tốt nhất, bandit sẽ tiếp tục chọn nó cho mọi quyết định trong khoảng đó. HG-LinUCB trừ đi một **mức phạt tải tức thời** khỏi điểm:

$$Q_t(w) = \underbrace{\hat{\theta}_w^\top x_{t,w}}_{\text{giá trị học được}} + \underbrace{\alpha\sqrt{x_{t,w}^\top A_w^{-1} x_{t,w}}}_{\text{khuyến khích khám phá}} - \underbrace{\lambda \cdot \text{LoadRatio}_{t,w}}_{\text{phạt tải}},$$

trong đó $\alpha = \lambda = 0{,}5$ là trọng số khám phá và phạt tải; $x_{t,w}^\top A_w^{-1} x_{t,w}$, bình phương chuẩn của $x_{t,w}$ theo $A_w^{-1}$, lớn khi mô hình của worker có ít dữ liệu theo hướng của $x_{t,w}$; còn, với các giới hạn slot dương trong đánh giá, $\text{LoadRatio}_{t,w} = \text{ActiveTasks}_{t,w}/\text{MaxParallel}_w$, được đọc trước khi đặt chỗ cho tác vụ $t$ (trong trường hợp tổng quát, cài đặt thay giới hạn slot không dương bằng 4 và chặn trên tỉ lệ ở 1). Mức phạt là một prior đặt bằng tay, dùng số tác vụ đang chạy tại đúng thời điểm dispatch — thông tin mà bộ học nếu không thì chỉ thu được chậm qua phần thưởng trễ. Bandit bù cho heuristic thứ nó thiếu (ước lượng tác vụ này sẽ chạy thế nào trên worker này), còn mức phạt tường minh phản ứng với mức chiếm slot hiện tại mà không cần chờ mô hình phần thưởng học tác động của nó. Vì mức phạt dùng *tỉ lệ* slot đang bận thay vì số tác vụ tuyệt đối, một $\lambda$ lớn khiến bộ lập lịch giống, nhưng không trùng với, LeastLoaded.

### 5.3. Các yêu cầu triển khai

Đưa bộ học vào một hệ thống đồng thời, chạy trong container, làm lộ ra bốn yêu cầu mà các kiểm thử ban đầu của chúng tôi không phát hiện, và mỗi yêu cầu đều từng khiến một LinUCB đúng về thuật toán hoạt động kém trong giai đoạn đưa vào chạy (Bảng 2). Chúng tôi trình bày chúng vì cho rằng chúng áp dụng được cho bất kỳ bandit nào triển khai trong một hệ phân tán.

**Bảng 2.** Các yêu cầu triển khai cho một contextual bandit bên trong Hybrid-Grid.

| Yêu cầu | Vi phạm dẫn tới |
|---|---|
| **R1.** Đóng băng ngữ cảnh tại thời điểm quyết định và dùng lại khi cập nhật | mô hình được khớp với trạng thái worker mà chính sách không thể thấy |
| **R2.** Rà soát chiều nào thay đổi, xác định đầu vào thừa hoặc không hoạt động | các chiều trùng với bias hoặc không bao giờ đổi thêm tham số mà không thêm thông tin |
| **R3.** Cân thang phần thưởng với số hạng khuyến khích khám phá | phần thưởng chưa chuẩn hóa lấn át phần khám phá và việc khám phá sụp đổ |
| **R4.** Đọc năng lực worker từ cgroup của container, không phải của host | trong container, `NumCPU` và `/proc/meminfo` báo số của host, nên mọi worker khai cùng một năng lực |

R4 đáng được nói riêng vì nó không gây triệu chứng nào nhìn thấy được: trên cụm của chúng tôi, cả năm worker báo cùng số lõi và cùng bộ nhớ cho tới khi bộ phát hiện năng lực được sửa để đọc `cpu.max` và `memory.max` (cgroup v2) hoặc `cpu.cfs_quota_us` và `memory.limit_in_bytes` (v1), mang hạn mức CPU lẻ bằng đơn vị milli-core, và chuẩn hóa theo thang log. Bộ học vẫn tiếp tục chọn, nhưng các đặc trưng năng lực của nó không còn phân biệt được các worker. Bất kỳ bộ lập lịch nào dựa trên năng lực, chạy trên Docker hay Kubernetes với hạn mức khác nhau, đều có thể gặp đúng lỗi này.

## 6. Từ một lợi thế chưa xác lập đến một câu hỏi sắc hơn

Đánh giá trước đây của chúng tôi về HG-LinUCB dùng build sạch CPython (295 đơn vị dịch) trên cụm ở Mục 4.1, coordinator khởi động lại cho mỗi build, theo thiết kế khối ngẫu nhiên với 10 khối, kiểm định Wilcoxon ghép cặp **một phía** [18] hiệu chỉnh Holm [19], và Cliff's delta làm effect size [21]. Bảng 3 tóm tắt đánh giá đó; giao thức của nó khác Mục 8 và các con số không so sánh trực tiếp được với nhau.

**Bảng 3.** Kết quả trước đây của HG-LinUCB trên cụm ổn định (CPython). Δ là trung vị hiệu theo khối, HG-LinUCB trừ đối thủ.

| Điểm vận hành | Đối thủ | Δ (s) | $p_{\text{Holm}}$ | Cliff's δ | Quyết định có worker rảnh |
|---|---|---|---|---|---|
| `-j5` | LinUCB thuần | −8,95 | 0,003 | −0,84 | 100% |
| `-j5` | P2C | −4,66 | 0,003 | −0,78 | 100% |
| `-j5` | LeastLoaded | −1,12 | 0,053 | −0,23 | 100% |
| `-j10` | cả bốn bộ lập lịch | — | Friedman [20] $p = 0{,}375$ | — | 32,5–35,2% |

Hai cơ chế ở Mục 5.2 đã phát huy tác dụng: HG-LinUCB thắng LinUCB thuần và P2C với effect size lớn. So với LeastLoaded, nó dẫn trước ở tám trên mười khối, nhưng thí nghiệm không xác lập được lợi thế. Tái dựng trạng thái cụm tại từng lần dispatch cho một mẫu hình nhất quán với thứ hạng đó. Ở `-j5`, mọi quyết định của mọi bộ lập lịch đều được đưa ra khi có ít nhất một worker hoàn toàn rảnh, và các bộ lập lịch khác nhau ở chỗ có dùng worker rảnh đó hay không: LeastLoaded bỏ qua worker rảnh ở 0,0% quyết định, HG-LinUCB 0,1%, P2C 22,5% và LinUCB thuần 35,0%. LeastLoaded và HG-LinUCB gần như luôn chọn worker rảnh, và makespan của chúng gần nhau.

Câu hỏi ở Mục 4.4 bắt nguồn từ đây. Trên cụm đó, các worker chạy xấp xỉ đúng như năng lực khai báo, nên một worker rảnh thường cũng là một worker nhanh. **Chuyện gì xảy ra khi worker rảnh lại chính là worker chậm?** LeastLoaded vẫn sẽ chọn nó chừng nào nó còn rảnh. Bộ học có thể tránh nó, nhưng chỉ khi mô hình đã phản ánh được thay đổi — đó là lý do chúng tôi chuyển sang cơ chế quên. Chúng tôi lưu ý rằng nghiên cứu trước và Mục 8 khác nhau về workload và giao thức, nên bước chuyển từ cái này sang cái kia là động cơ, không phải một ablation đã đo: phép so sánh có kiểm soát về độ dài trí nhớ ở Mục 8 là giữa hai biến thể đều có chiết khấu.

## 7. HG-LinUCB-D: quên, mỗi worker một đồng hồ

### 7.1. Phép cập nhật

**Mỗi worker quên theo đồng hồ quan sát của riêng nó.** Khi một kết quả mới về cho worker $w$, chúng tôi giảm trọng số các quan sát trước đó của worker này theo hệ số $\gamma$ và thêm kết quả mới với trọng số đầy đủ. Kết quả của các worker khác, hay thời gian thực trôi qua, không làm cũ mô hình của nó. Gọi $n$ là số lần cập nhật mô hình đã được chấp nhận cho worker $w$, theo thứ tự các lần hoàn tất được xử lý, và $x_{w,n}$, $r_{w,n}$ là ngữ cảnh đã đóng băng lúc dispatch và phần thưởng của lần cập nhật thứ $n$. Với $A_{w,0} = I_d$ và $b_{w,0} = \mathbf{0}$:

$$A_{w,n} = \gamma A_{w,n-1} + (1-\gamma) I_d + x_{w,n} x_{w,n}^\top, \qquad b_{w,n} = \gamma\, b_{w,n-1} + r_{w,n}\, x_{w,n}, \qquad \hat\theta_{w,n} = A_{w,n}^{-1} b_{w,n}.$$

Khi bỏ chỉ số $n$, $A_w$, $b_w$ và $\hat\theta_w$ chỉ trạng thái được chấp nhận gần nhất. Khai triển ra, đây là hồi quy ridge với trọng số giảm dần theo hàm mũ và số hạng điều chuẩn không bị chiết khấu:

$$A_{w,n} = I_d + \sum_{i=1}^{n} \gamma^{\,n-i} x_{w,i} x_{w,i}^\top, \qquad b_{w,n} = \sum_{i=1}^{n} \gamma^{\,n-i} r_{w,i}\, x_{w,i}.$$

trong đó $i = 1,\dots,n$ chạy qua các lần cập nhật đã được chấp nhận của worker, nên trọng số $\gamma^{\,n-i}$ của một quan sát chỉ phụ thuộc vào số lần cập nhật worker đó nhận được sau nó. Số hạng $(1-\gamma)I_d$ khôi phục prior ridge ở mỗi bước; thiếu nó, số hạng điều chuẩn sẽ suy giảm cùng dữ liệu. Lúc dispatch, sau cửa sổ warm-start, điểm là điểm HG-LinUCB ở Mục 5.2 tính từ mô hình đã chiết khấu:

$$Q_t(w) = \hat\theta_w^\top x_{t,w} + \alpha\sqrt{x_{t,w}^\top A_w^{-1} x_{t,w}} - \lambda\,\text{LoadRatio}_{t,w}, \qquad w_t = \arg\max_{w \in \mathcal{W}_t} Q_t(w).$$

Vì dạng toàn phương giờ dùng ma trận đã chiết khấu, căn bậc hai của nó là độ rộng khám phá heuristic, không phải sai số chuẩn đã hiệu chuẩn của ước lượng chiết khấu. Ngữ cảnh được đóng băng lúc dispatch và dùng lại khi cập nhật (R1); warm-start, mức phạt tải và phần thưởng giống Mục 4.3 và 5.2. Với $\gamma = 1$, phép cập nhật trở về HG-LinUCB. Trong toàn bài, HG-LinUCB-D chỉ cấu hình đồng hồ theo từng worker (`--discount-mode=arm`) với bố cục 12 đặc trưng đầy đủ và không căn giữa phần thưởng.

### 7.2. Vì sao đồng hồ riêng cho từng worker

**Chúng tôi chỉ làm cũ bằng chứng của một worker khi có kết quả mới cho chính worker đó.** Một đồng hồ theo dispatch sẽ làm cũ cả bằng chứng của những worker không được chọn. Với cơ chế khôi phục ridge và phần thưởng âm, điều đó sẽ kéo ước lượng của một worker đang bị tránh về phía prior lạc quan bằng 0 và khuyến khích lấy mẫu lại nó. Chúng tôi chọn đồng hồ theo từng worker để giữ lại bằng chứng về một sự chậm đi kéo dài; các thí nghiệm trong bài không so sánh hai loại đồng hồ.

Lựa chọn này có cái giá, và chúng tôi nói thẳng. Nó không bảo đảm thử lại worker sau khi worker hồi phục: một worker bị tránh vẫn có thể được chọn khi ngữ cảnh tác vụ, ứng viên sẵn có hay điểm của đối thủ thay đổi, nhưng riêng thời gian trôi qua không làm mới mô hình của nó. Kết quả về muộn được nhận với trọng số đầy đủ, bất kể tác vụ đã được dispatch từ bao lâu.

### 7.3. Đọc γ như độ dài trí nhớ

Hệ số chiết khấu quyết định bao nhiêu kết quả gần đây chi phối mô hình của một worker. Bảng 4 đưa ra ba cách đọc, đều là tính chất của trọng số trên *các lần cập nhật của chính worker đó*, không phải số dispatch toàn cụm.

**Bảng 4.** Trí nhớ ứng với hai hệ số chiết khấu được đánh giá ở Mục 8.

| Đại lượng | γ = 0,80 | γ = 0,98 |
|---|---|---|
| Tổng trọng số quan sát tiệm cận $1/(1-\gamma)$ | 5 | 50 |
| Chu kỳ bán rã $\log 0{,}5 / \log\gamma$ (lần cập nhật) | 3,1 | 34,3 |
| Cỡ mẫu hiệu dụng tiệm cận của trọng số $(1+\gamma)/(1-\gamma)$ | 9 | 99 |

Với $0<\gamma<1$ và $n\to\infty$, đại lượng thứ nhất là giới hạn của $\sum_i \gamma^{\,n-i}$, không tính số hạng ridge; chu kỳ bán rã là số lần cập nhật tiếp theo của cùng worker làm trọng số một quan sát giảm còn một nửa; cỡ mẫu hiệu dụng là giới hạn của $(\sum_i \gamma^{\,n-i})^2 / \sum_i \gamma^{\,2(n-i)}$, không phải số tác vụ đã quan sát. Đây là tính chất đại số của trọng số, không phải thời gian thích nghi. Với γ = 0,80, ba kết quả gần nhất chiếm khoảng 49% tổng trọng số quan sát tiệm cận; với γ = 0,98, một worker được dùng thường xuyên vẫn mang phần lớn lịch sử của một build 152 tác vụ khi build kết thúc. Mục 8 đo xem khác biệt đó làm gì với việc chọn worker trong một kịch bản; chúng tôi không khẳng định 0,80 là giá trị đúng ở nơi khác.

### 7.4. Thuật toán và chi phí

```
Thuật toán 1: HG-LinUCB-D (một quyết định dispatch và một kết quả)
──────────────────────────────────────────────────────────────────────
Tham số: α (thưởng khám phá), N (cửa sổ warm-start), λ (trọng số phạt tải), γ (chiết khấu)
Trạng thái mỗi worker w: A_w ∈ R^{d×d} (khởi tạo I_d), b_w ∈ R^d (khởi tạo 0), lưu sẵn A_w^{-1}
Toàn cục: D = số quyết định tới nay (ban đầu bằng 0)

SELECT(tác vụ t, tập ứng viên khác rỗng W_t):
  1  D ← D + 1
  2  nếu |W_t| = 1: trả về worker duy nhất                  ▷ không có lựa chọn, không lưu ngữ cảnh
  3  nếu D ≤ N:                                             ▷ warm-start thụ động
  4      w_t ← một ứng viên ít tải nhất;  x_{t,w_t} ← BuildContext(t, w_t)
  5  ngược lại:
  6      với mỗi w ∈ W_t:
  7          x_{t,w} ← BuildContext(t, w)                   ▷ Bảng 1, đọc trạng thái TẠI ĐÂY
  8          Q_t(w) ← θ̂_wᵀx_{t,w} + α·sqrt(x_{t,w}ᵀ A_w^{-1} x_{t,w}) − λ·LoadRatio_{t,w}
  9      w_t ← argmax_{w ∈ W_t} Q_t(w)
 10  pending[t] ← x_{t,w_t};  trả về w_t

RECORDOUTCOME(worker w, phần thưởng r_t, success, tác vụ t):
 11  nếu r_t không hữu hạn hoặc không có pending[t]: trả về
 12  x ← pending[t]; xóa mục này
 13  A′ ← γ·A_w + (1−γ)·I_d + x xᵀ;   b′ ← γ·b_w + r_t·x     ▷ đồng hồ theo từng worker
 14  nếu A′, b′ hữu hạn và nghịch đảo Cholesky của A′ thành công, cho kết quả hữu hạn:
         A_w ← A′;  b_w ← b′;  A_w^{-1} ← (A′)^{-1}               ▷ nếu không, giữ nguyên mô hình cũ
──────────────────────────────────────────────────────────────────────
```

$\hat\theta_w = A_w^{-1} b_w$ được tính lại khi worker được chấm điểm. Vì phép cập nhật có chiết khấu không phải thay đổi hạng một của ma trận trước đó, lối tắt Sherman–Morrison [17] mà HG-LinUCB dùng không còn áp dụng được, và nghịch đảo được dựng lại bằng phân rã Cholesky. Mỗi `Select` tốn $O(m d^2)$ và mỗi kết quả $O(d^3)$, với trạng thái mô hình $O(m d^2)$ cộng $O(Pd)$ cho ngữ cảnh đã đóng băng của $P$ tác vụ đang chờ kết quả. Với $d = 12$ và $m = 5$ đây là các ma trận nhỏ; chúng tôi không đo riêng bước chấm điểm.

**Điều chúng tôi khẳng định về lý thuyết, và điều chúng tôi không khẳng định.** HG-LinUCB-D tính một ước lượng ridge có trọng số theo hàm mũ với $A_w \succeq I_d$ và chấm điểm ứng viên theo nguyên tắc lạc quan. Số hạng khuyến khích khám phá của nó là độ rộng LinUCB thông thường chứ không phải độ rộng mà D-LinUCB suy ra cho ước lượng có trọng số, và đồng hồ của nó tính theo từng worker thay vì theo vòng, nên các bảo đảm của [24] và [10] không chuyển sang được. Chúng tôi trình bày nó như một thiết kế hệ thống được đánh giá bằng thực nghiệm.

## 8. Đánh giá

### 8.1. Thiết lập và giao thức

**Workload.** abseil-cpp LTS 20250512.1 (commit `76bb243`, Release, C++17, tắt test), build bằng CMake và Ninja qua `hgbuild ninja --no-fallback`, nên mọi **152 đơn vị dịch mỗi build** đều được biên dịch từ xa. Mỗi build được đo là build sạch: đầu ra build và cache của builder được xóa trước khi bấm giờ, và mọi bản ghi tác vụ được giữ lại đều có `from_cache=false`. Thời gian đo bao trùm lệnh build; phần cấu hình và dọn dẹp nằm ngoài.

**Cụm.** Năm worker ở Mục 4.1 dưới dạng container Docker trên một host (2 × Xeon E5-2686 v4), cùng coordinator 0,25 CPU và builder 2 CPU. Build chạy ở `-j3`, nên cụm luôn có nhiều slot trống hơn số tác vụ đang chờ: bối cảnh mà bộ lập lịch thực sự có lựa chọn.

**Suy giảm âm thầm.** Tại một mốc dispatch cố định, `stress-ng --cpu 3` khởi động bên trong container của hai worker và chạy tới hết phiên. Nó tranh chấp chính hạn mức CPU của container, nên năng lực khai báo, giới hạn slot và thông tin đăng ký của worker không đổi. So với một tham chiếu riêng không tiêm tải, các tác vụ trên worker suy giảm ở build 2 có tỉ số trung vị gộp về thời gian biên dịch là **4,03**; với mỗi tác vụ, tham chiếu là trung vị thời gian của cùng worker và cùng kích thước mã đã tiền xử lý, gộp qua cả hai build, bốn bộ lập lịch được trình bày và năm khối tham chiếu. Con số này mô tả cường độ của sự chậm đi được tiêm vào; nó không kiểm soát mức đồng thời phụ thuộc vào bộ lập lịch. Chúng tôi đánh giá hai kịch bản:

- **S1 (chính, 15 khối):** worker-4 (1,0 CPU) và worker-5 (1,1 CPU) — hai worker mạnh nhất, giữ 2,1 trong 4,0 lõi và 5 trong 10 slot của cụm — suy giảm từ dispatch 101.
- **S2 (giữ lại một phần, 10 khối):** worker-3 (0,8 CPU) và worker-5 (1,1 CPU) suy giảm từ dispatch 131.

**Phiên.** Mỗi ô là một phiên hai build liên tiếp trên cùng coordinator. Trạng thái của bộ học được giữ từ build 1 sang build 2: build 1 là build học, trong đó warm-start kết thúc và sự suy giảm bắt đầu, còn **build 2 là build được đo**. Coordinator khởi động lại cho mỗi ô, nên mọi bộ lập lịch bắt đầu mỗi phiên từ trạng thái lạnh. Thời điểm bắt đầu được ghi khi tải nền được xác nhận đang chạy, tại dispatch 105–108 ở S1 và 134–139 ở S2 trên các bộ lập lịch. Với γ = 0,80, đã có 44–46 (S1) và 13–16 (S2) lần dispatch diễn ra sau thời điểm xác nhận khi build 2 bắt đầu. Hình 3 tóm tắt cụm, hai kịch bản và dòng thời gian của một ô.

<img src="fig/hgd/out/thiet-lap-vi.svg" width="100%" alt="Hình 3. Thiết lập thí nghiệm: năm worker trên một host, hai kịch bản suy giảm, và dòng thời gian của một ô">

**Hình 3.** Thiết lập thí nghiệm. **(a)** Năm worker là năm container trên cùng một host; chiều rộng mỗi khối tỉ lệ với hạn mức CPU, các ô vuông là slot. Ở mỗi kịch bản, hai worker (ô gạch chéo) chạy `stress-ng --cpu 3` bên trong container tới hết phiên; hạn mức CPU, số slot và thông tin đăng ký của chúng không đổi. **(b)** Một ô thí nghiệm là một phiên hai build trên cùng coordinator; trạng thái học được giữ từ build 1 sang build 2, và chỉ build 2 được đo. Tải nền được kích hoạt tại dispatch 101 (S1) hoặc 131 (S2) và được xác nhận đang chạy tại dispatch 105–108 hoặc 134–139; với γ = 0,80, đã có 44–46 (S1) hoặc 13–16 (S2) dispatch diễn ra sau thời điểm xác nhận khi build 2 bắt đầu. Warm-start 1–100 chỉ áp dụng cho HG-LinUCB-D.

**Thiết kế và phân tích.** Mỗi khối chạy cả năm bộ lập lịch đã đăng ký, mỗi bộ đúng một lần, theo thứ tự hình vuông Latin ngẫu nhiên 5 × 5 (mỗi bộ đứng ở mỗi vị trí đúng một lần trong mỗi nhóm năm khối); phần so sánh chính trình bày bốn bộ, với lý do lược bỏ được giải thích ở Mục 9.3. Mỗi kịch bản mở đầu bằng một ô làm nóng bị loại. Số đo chính là thời gian build 2. Với mỗi kịch bản, chúng tôi so HG-LinUCB-D (γ = 0,80) với LeastLoaded, SED và γ = 0,98 bằng kiểm định Wilcoxon dấu-hạng **hai phía** [18], hiệu chỉnh Holm [19] được áp dụng riêng cho từng kịch bản trên họ bốn so sánh ban đầu, gồm cả baseline được lược khỏi phần so sánh chính (Mục 9.3), hệ số tương quan rank-biserial ghép cặp $r_{\text{rb}}$, và trung vị hiệu theo khối kèm khoảng tin cậy bootstrap 95% (10.000 lần lấy mẫu lại các hiệu ghép cặp theo khối; khoảng biên, không phải khoảng đồng thời đã hiệu chỉnh Holm). Phần trăm là trung vị hiệu ghép cặp chia cho trung vị của baseline. Quy tắc hợp lệ của ô và chạy lại được cố định trong bản đăng ký trước; mọi ô được báo cáo đều hoàn tất mà không có lỗi, chạy lại hay gián đoạn.

**Nguồn gốc.** Kịch bản và giá trị γ = 0,80 được chọn qua các lượt pilot khám phá trên cấu hình S1, trong đó đã thử bảy cấu hình HG-LinUCB-D khác mặc định cùng cấu hình mặc định; các pilot cũng thử ba thiết lập của baseline cục bộ được lược bỏ, và toàn bộ lịch sử tìm kiếm được ghi trong bản đăng ký. Dữ liệu pilot bị loại khỏi mọi kết quả ở đây. Cài đặt, tham số, kịch bản, số khối và phân tích sau đó được đóng băng trong một tài liệu đăng ký trước nội bộ trước khi thu bất kỳ dữ liệu nào được báo cáo; tài liệu này được ghi tại commit `5c25935` của kho mã dự án (ngày 25/10/2026) và sẽ được công bố cùng kho lưu trữ nêu ở mục Dữ liệu và mã nguồn. S2 không được dùng để chọn, nhưng một lượt kiểm tra công cụ trên cấu hình của nó với hai bộ lập lịch đã được xem trước khi đóng băng, nên chúng tôi mô tả nó là xác nhận **giữ lại một phần** chứ không phải xác nhận mù.

### 8.2. Các baseline

Bốn bộ lập lịch được trình bày:

1. **LeastLoaded** — worker có ít tác vụ đang chạy nhất.
2. **SED** — shortest expected delay: worker có (số tác vụ đang chạy + 1) / CPU khai báo nhỏ nhất.
3. **HG-LinUCB-D, γ = 0,98** — HG-LinUCB-D với hệ số chiết khấu mặc định, trí nhớ dài, giống hệt nghiệm thức ngoại trừ γ.
4. **HG-LinUCB-D, γ = 0,80** — nghiệm thức.

Cả hai cấu hình HG-LinUCB-D dùng $\alpha = 0{,}5$, $N = 100$ và $\lambda = 0{,}5$.

### 8.3. Kết quả

**Bảng 5.** Thời gian build 2, HG-LinUCB-D (γ = 0,80) so với từng baseline. Δ là trung vị hiệu theo khối (nghiệm thức trừ baseline; âm nghĩa là HG-LinUCB-D nhanh hơn), kèm khoảng tin cậy bootstrap 95%. $r_{\text{rb}} = -1$ nghĩa là HG-LinUCB-D nhanh hơn ở mọi khối.

| Kịch bản | Baseline | Trung vị baseline (s) | Δ (s) | KTC 95% | % | $p_{\text{Holm}}$ | $r_{\text{rb}}$ | Số khối nhanh hơn |
|---|---|---|---|---|---|---|---|---|
| S1 (trung vị 104,2 s) | LeastLoaded | 134,7 | −29,21 | [−33,89; −26,85] | −21,7% | 0,00024 | −1 | 15/15 |
| | SED | 147,8 | −44,13 | [−44,61; −41,54] | −29,9% | 0,00024 | −1 | 15/15 |
| | γ = 0,98 | 115,9 | −10,45 | [−16,42; −7,46] | −9,0% | 0,00024 | −1 | 15/15 |
| S2 (trung vị 96,2 s) | LeastLoaded | 137,1 | −42,08 | [−46,01; −38,57] | −30,7% | 0,0078 | −1 | 10/10 |
| | SED | 136,6 | −41,35 | [−42,65; −38,17] | −30,3% | 0,0078 | −1 | 10/10 |
| | γ = 0,98 | 109,6 | −12,04 | [−17,98; −8,73] | −11,0% | 0,0078 | −1 | 10/10 |

**Lợi thế so với LeastLoaded và SED nhất quán qua các khối.** HG-LinUCB-D nhanh hơn ở cả 15 khối của S1 và cả 10 khối của S2, với trung vị mức giảm ghép cặp 29–44 s và khoảng tin cậy nằm xa 0. Khi mọi khối đều nghiêng về nghiệm thức, kiểm định chính xác hai phía cho $p = 2^{-14}$ với 15 khối và $2^{-9}$ với 10 khối, và hiệu chỉnh Holm trên bốn so sánh biến chúng thành 0,00024 và 0,0078. Các giá trị p đã hiệu chỉnh phản ánh chiều nhất quán này trong các so sánh đã đăng ký; chúng không xóa đi các giới hạn đến từ việc chọn kịch bản và thiết lập một host.

**Thiết lập trí nhớ ngắn cải thiện thời gian build ở cả hai kịch bản.** Đổi γ từ 0,98 sang 0,80, giữ nguyên mọi thiết lập khác, làm giảm thời gian build 2 ở mọi khối, với trung vị hiệu ghép cặp 10,5 s ở S1 và 12,0 s ở S2. Phép so sánh này đo tác động của thiết lập chiết khấu như đã cài đặt, gồm cả tác động của nó lên ước lượng ridge và lên số hạng khuyến khích khám phá.

**Kết quả lặp lại trên kịch bản giữ lại một phần.** S2 làm suy giảm một cặp worker khác ở một thời điểm khác, và cho bộ học ít dispatch sau thời điểm bắt đầu hơn trước khi build được đo bắt đầu — 13–16 so với 44–46 ở S1. Lợi thế so với hai heuristic ít nhất cũng lớn như ở S1.

**Thời gian build cũng ổn định hơn.** Độ lệch chuẩn giữa các khối của thời gian build 2 với HG-LinUCB-D là 3,1 s ở S1 và 3,3 s ở S2, so với 11,2 s và 9,9 s của LeastLoaded, 4,7 s và 4,4 s của SED, và 4,8 s và 5,1 s của γ = 0,98. Chúng tôi báo cáo đây là độ biến thiên quan sát được; chúng tôi không kiểm định nó.

### 8.4. Việc chọn worker thay đổi thế nào

**Nhật ký cho thấy các cách phân bổ khác nhau ra sao.** Chúng tôi xem các tác vụ build 2 đi đâu, phân bổ thay đổi thế nào sau thời điểm xác nhận, và các thành phần điểm đứng sau mỗi lựa chọn. Các phân tích này mang tính mô tả; các kết luận suy diễn là những kết luận ở Bảng 5. Bảng 6 báo tỉ lệ trung bình theo từng worker và tỉ lệ gộp theo trung vị; Bảng 7 và các tổng hợp điểm dùng trung vị qua các khối.

**Các tác vụ đã đi đâu.**

**Bảng 6.** Tỉ lệ trung bình của 152 tác vụ build 2 mà mỗi worker nhận (%), và tỉ lệ trung vị gửi tới hai worker suy giảm cộng lại. Worker suy giảm in đậm.

| Kịch bản | Bộ lập lịch | w1 (0,5) | w2 (0,6) | w3 (0,8) | w4 (1,0) | w5 (1,1) | Tới worker suy giảm |
|---|---|---|---|---|---|---|---|
| S1 | HG-LinUCB-D 0,80 | 19,5 | 33,8 | 42,8 | **1,1** | **2,9** | **2,6%** |
| | HG-LinUCB-D 0,98 | 12,9 | 23,0 | 47,1 | **7,6** | **9,4** | 17,1% |
| | LeastLoaded | 17,5 | 23,9 | 30,4 | **13,5** | **14,7** | 26,3% |
| | SED | 0,0 | 0,0 | 61,4 | **16,8** | **21,8** | 38,8% |
| S2 | HG-LinUCB-D 0,80 | 19,6 | 29,0 | **1,8** | 47,6 | **1,9** | **3,3%** |
| | HG-LinUCB-D 0,98 | 10,5 | 19,4 | **5,1** | 54,6 | **10,4** | 15,1% |
| | LeastLoaded | 24,3 | 23,3 | **11,7** | 28,0 | **12,6** | 23,7% |
| | SED | 0,0 | 0,0 | **14,5** | 66,1 | **19,4** | 34,2% |

Cách phân bổ khác nhau giữa các chính sách. **LeastLoaded** gửi khoảng một phần tư build được đo tới cặp worker suy giảm, vì slot của chúng thường trống. **SED** gửi hơn một phần ba: ở S1, hai worker suy giảm là hai worker có nhiều CPU khai báo nhất, nên cách cân theo năng lực hướng nó về phía chúng, và ở cả hai kịch bản nó không bao giờ dùng hai worker nhỏ nhất. **γ = 0,98** gửi ít hơn LeastLoaded khoảng một phần ba. **γ = 0,80** dồn gần như toàn bộ build được đo về ba worker khỏe, kể cả hai worker nhỏ nhất mà SED không dùng. Hình 4 trình bày cùng số liệu dưới dạng thanh xếp chồng.

<img src="fig/hgd/out/phan-bo-vi.svg" width="640" alt="Hình 4. Tỉ lệ tác vụ build 2 mà mỗi worker nhận, theo bộ lập lịch và kịch bản">

**Hình 4.** Tỉ lệ trung bình của 152 tác vụ build 2 mà mỗi worker nhận (số liệu Bảng 6). Mỗi thanh là một bộ lập lịch, chia theo worker từ nhạt (0,5 CPU) đến đậm (1,1 CPU); đoạn gạch chéo là worker suy giảm. Tỉ lệ trung vị gộp tới worker suy giảm nằm ở cột cuối của Bảng 6. D-0,80 và D-0,98 là HG-LinUCB-D với γ = 0,80 và 0,98; LL là LeastLoaded.

**Phân bổ thay đổi thế nào sau thời điểm bắt đầu.** Bảng 7 theo dõi tỉ lệ gửi tới worker suy giảm theo các cửa sổ 20 dispatch, đếm từ thời điểm xác nhận ($k$ = số thứ tự dispatch trừ dispatch tại thời điểm bắt đầu, tính riêng cho từng ô).

**Bảng 7.** Tỉ lệ dispatch gửi tới worker suy giảm trong 160 dispatch đầu tiên sau thời điểm xác nhận (trung vị qua các khối, %). Trên mọi bộ lập lịch, build 2 bắt đầu tại $k = 45$–48 ở S1 (cửa sổ 41–60) và $k = 14$–19 ở S2 (cửa sổ 1–20).

| Kịch bản | Bộ lập lịch | 1–20 | 21–40 | 41–60 | 61–80 | 81–100 | 101–120 | 121–140 | 141–160 |
|---|---|---|---|---|---|---|---|---|---|
| S1 | HG-LinUCB-D 0,80 | 25 | **5** | 10 | 5 | 5 | 5 | 0 | 0 |
| | HG-LinUCB-D 0,98 | 45 | 25 | 25 | 15 | 25 | 15 | 15 | 15 |
| | LeastLoaded | 25 | 25 | 30 | 25 | 25 | 25 | 30 | 30 |
| | SED | 45 | 40 | 35 | 35 | 45 | 40 | 40 | 40 |
| S2 | HG-LinUCB-D 0,80 | 15 | **5** | 0 | 2,5 | 0 | 0 | 0 | 0 |
| | HG-LinUCB-D 0,98 | 22,5 | 12,5 | 20 | 15 | 10 | 15 | 10 | 15 |
| | LeastLoaded | 25 | 25 | 22,5 | 27,5 | 25 | 25 | 22,5 | 25 |
| | SED | 45 | 45 | 30 | 32,5 | 32,5 | 25 | 37,5 | 30 |

Tới các dispatch 21–40 sau thời điểm xác nhận, tỉ lệ trung vị của γ = 0,80 là 5% ở cả hai kịch bản; các cửa sổ sau dao động 0–10% ở S1 và 0–2,5% ở S2. Phân bổ của γ = 0,98 giảm từ từ hơn, trong khi LeastLoaded và SED tiếp tục gửi khoảng một phần tư công việc trở lên tới cặp worker suy giảm. Trục là số dispatch chứ không phải giây, và các cửa sổ khá thô: bảng mô tả sự thay đổi phân bổ, không phải một thời gian thích nghi được đo chính thức. Hình 5 vẽ lại Bảng 7 để thấy xu hướng theo thời gian.

<img src="fig/hgd/out/theo-cua-so-vi.svg" width="640" alt="Hình 5. Tỉ lệ dispatch gửi tới worker suy giảm theo các cửa sổ 20 dispatch sau thời điểm xác nhận">

**Hình 5.** Tỉ lệ dispatch gửi tới worker suy giảm theo các cửa sổ 20 dispatch sau thời điểm xác nhận: số liệu của Bảng 7 vẽ thành đường. Mỗi điểm là trung vị qua các khối của một cửa sổ, không phải quỹ đạo của một khối; các điểm được dịch ngang nhẹ để không chồng lên nhau. Nền xám là cửa sổ chứa lúc build 2 bắt đầu. D-0,80 và D-0,98 là HG-LinUCB-D với γ = 0,80 và 0,98; LL là LeastLoaded.

**Bộ học đã ước lượng gì.** Nhật ký chẩn đoán ghi giá trị học được $\mu_{t,w} = \hat\theta_w^\top x_{t,w}$ của từng ứng viên tại mỗi quyết định, đánh chỉ số theo tác vụ $t$. Với mỗi quyết định có cả một worker khỏe và một worker suy giảm cùng rảnh, chúng tôi lấy khoảng cách giữa giá trị học được tốt nhất của nhóm khỏe và của nhóm suy giảm:

$$G_t = \max_{w \in \mathcal{W}_t^{\text{healthy},0}} \mu_{t,w} - \max_{w \in \mathcal{W}_t^{\text{degraded},0}} \mu_{t,w},$$

trong đó $\mathcal{W}_t^{\text{healthy},0}$ và $\mathcal{W}_t^{\text{degraded},0}$ là hai tập ứng viên đủ điều kiện, lần lượt thuộc nhóm khỏe và nhóm suy giảm, không có tác vụ nào đang chạy (cả hai tập đều khác rỗng), và $\mu_{t,w}$ tính trên thang phần thưởng. Khoảng cách dương nghĩa là mô hình ưu tiên một worker khỏe trước khi cộng số hạng khuyến khích khám phá và trừ mức phạt tải; giới hạn ở các worker rảnh loại mức phạt tải khỏi phép so sánh. Các quyết định như vậy chiếm 2.280 trên 2.280 (S1) và 1.513 trên 1.520 (S2) quyết định build 2 của γ = 0,80, và 2.166 và 1.386 của γ = 0,98.

Trên build 2, trung vị khoảng cách là **0,0645** (S1) và **0,0600** (S2) với γ = 0,80, so với **0,0196** và **0,0262** với γ = 0,98 — lần lượt lớn gấp khoảng 3,3 và 2,3 lần khi trí nhớ ngắn hơn. Trên thang log-thời gian đã biến đổi ngược của mô hình, khoảng cách 0,06 và 0,02 tương ứng với tỉ số khoảng 2,0 và 1,3 của $1 + \widetilde{T}$, trong đó $\widetilde{T}_{t,w} = 120\,001^{-\mu_{t,w}} - 1$ là thời gian biên dịch do mô hình ngụ ý, tính bằng mili giây. Đây là các tương phản do mô hình ngụ ý giữa ứng viên rảnh tốt nhất của mỗi nhóm, không phải dự đoán độ trễ trung bình số học, và chúng không so sánh trực tiếp được với tỉ số bốn lần ở Mục 8.1.

**Số hạng khuyến khích khám phá quyết định bao nhiêu lần.** Sau warm-start, chúng tôi đếm các quyết định mà việc cộng số hạng khuyến khích khám phá đã đổi người thắng: worker cực đại hóa giá trị học được trừ mức phạt tải không phải là worker cực đại hóa toàn bộ điểm. Ở build 2, điều này xảy ra ở **2,0%** (S1) và **1,6%** (S2) quyết định với γ = 0,80, và ở **18,4%** và **19,7%** với γ = 0,98. Khi giá trị học được tách các worker rõ ràng, số hạng khuyến khích khám phá hiếm khi lật ngược chúng; khi không, khoảng một trong năm quyết định do số hạng khuyến khích khám phá định đoạt. Một lần đổi người thắng có thể xảy ra giữa hai worker khỏe, nên thống kê này không đếm riêng việc khám phá vào worker suy giảm hay ước lượng chi phí của nó; và đây là phân rã các quyết định đã ghi, không phải phản thực tế, vì bỏ số hạng khuyến khích khám phá sẽ thay đổi cả quỹ đạo.

**Build kết thúc ở đâu.** Theo dấu thời gian hoàn tất tác vụ của coordinator, lần hoàn tất cuối cùng được ghi của build 2 rơi vào worker suy giảm ở **1 trên 15** khối S1 và **3 trên 10** khối S2 với γ = 0,80, so với 15/15 và 10/10 của SED, 9/15 và 9/10 của LeastLoaded, và 12/15 và 8/10 của γ = 0,98.

Gộp lại, các quan sát này nhất quán với việc giảm mức tiếp xúc với worker suy giảm góp phần vào lợi thế về thời gian build. Chúng nối điểm học được với lựa chọn thực tế, nhưng không định lượng được bao nhiêu phần lợi ích đến từ mỗi thành phần điểm hay từ việc tránh được tác vụ chậm cuối cùng.

## 9. Thảo luận

### 9.1. Các phát hiện chính

**Một slot trống không có nghĩa là một worker hiệu quả.** Ở S1 và S2, hạn mức CPU và giới hạn slot đã đăng ký giữ nguyên trong khi tốc độ thực thi chậm đi khoảng bốn lần. HG-LinUCB-D dùng kết quả quan sát được để dồn phần lớn build được đo về các worker khỏe, và hoàn thành nhanh hơn LeastLoaded và SED ở mọi khối, nhanh hơn 21,7–30,7%. SED cho thấy rủi ro của việc tin vào khai báo: ở S1, cách cân theo năng lực của nó ưu tiên đúng hai worker đã trở nên chậm nhất.

**Thiết lập chiết khấu có ý nghĩa trong cài đặt này.** Các lượt chạy γ = 0,80 kết hợp khoảng cách giá trị học được giữa worker khỏe và suy giảm lớn hơn, ít quyết định do số hạng khuyến khích khám phá định đoạt hơn, ít lần gán cho worker suy giảm hơn và build ngắn hơn so với γ = 0,98. Nhật ký ủng hộ cách giải thích này, nhưng không tách riêng được đóng góp của từng thành phần điểm.

**Phép so sánh chưa ngã ngũ trước đây và kết quả hiện tại khớp vào cùng một bức tranh.** Trên cụm ổn định, một worker rảnh thường cũng là một worker nhanh, và LeastLoaded vốn đã chọn worker rảnh. Khi tốc độ của worker lệch khỏi khai báo, chọn đúng đòi hỏi thông tin không nằm trong số tác vụ tức thời và năng lực khai báo.

### 9.2. Ý nghĩa thực tiễn

**Máy trạm dùng chung là bối cảnh triển khai mà công trình này hướng tới.** Bối cảnh dự kiến của Hybrid-Grid — máy của một nhóm cho nhau mượn lõi rảnh để build — là nơi worker có thể suy giảm mà không báo trước. Kết quả hiện tại gợi ý rằng chọn worker dựa trên kết quả, với trí nhớ ngắn riêng cho từng worker, có thể giúp ích khi có tranh chấp CPU kéo dài và không được khai báo, mà không cần tín hiệu mới nào từ worker và không thêm tham số lập lịch nào so với HG-LinUCB ngoài hệ số chiết khấu. Chúng không chứng minh khả năng bảo vệ trước mọi hoạt động tùy ý của chủ máy; đó là điều cần kiểm tra tiếp theo.

**Hãy đo những gì bộ lập lịch nhìn thấy.** Hai trong bốn yêu cầu ở Mục 5.3 liên quan đến khả năng quan sát, và nhật ký chẩn đoán từng ứng viên ở Mục 3.4 là thứ làm nên Mục 8.4. Ghi điểm của mọi ứng viên ở mọi quyết định tốn khoảng một kilobyte mỗi tác vụ, và biến câu "bộ học làm tốt hơn" thành một lời giải thích về những gì nó đã ước lượng và điều đó đã định hình việc phân bổ ra sao.

### 9.3. Giới hạn

(1) *Phạm vi.* Kịch bản được nghiên cứu — một cụm còn dư năng lực dispatch, trong đó một số worker mất tốc độ mà không thay đổi năng lực khai báo — được xác định qua các thí nghiệm khám phá, và kết luận của chúng tôi chỉ áp dụng cho kịch bản này. Ngoài họ kịch bản này, các thí nghiệm của chúng tôi khi không có suy giảm hoặc khi cụm bão hòa không thấy HG-LinUCB-D có lợi thế so với heuristic tốt nhất đã thử. (2) *Chọn tham số.* γ = 0,80 được chọn qua pilot trên cấu hình S1; vì vậy S1 không nằm ngoài mẫu, và S2 chỉ được giữ lại một phần (Mục 8.1). (3) *Baseline được lược bỏ.* Một baseline học từ kết quả do chúng tôi cài đặt và đã đăng ký được lược khỏi phần so sánh chính vì phân tích sau đó phát hiện lỗi chuẩn hóa/thăm dò lại. Kết quả của phiên bản đóng băng vẫn được giữ trong hồ sơ thí nghiệm; lợi thế so với các chính sách theo độ trễ đơn giản hơn chưa được xác lập. (4) *Một host.* Mọi worker dùng chung một host Docker, nên đánh giá không kiểm tra biến động mạng giữa các host, lệch đồng hồ hay các máy vật lý độc lập. (5) *Một workload và một dạng suy giảm.* abseil-cpp, với tranh chấp CPU từ `stress-ng` bên trong hạn mức của worker, bắt đầu giữa phiên và không bao giờ kết thúc. Nhiễu bộ nhớ hay I/O, tải gián đoạn và sự hồi phục chưa được nghiên cứu, và Mục 7.2 giải thích vì sao hồi phục là điểm yếu đã biết của đồng hồ theo từng worker. (6) *Trạng thái đã học.* Build được đo là build thứ hai của phiên, sau khi bộ học đã quan sát sự suy giảm; chúng tôi không đo một bộ học lần đầu gặp suy giảm ngay trong build được đo. (7) *Ngữ cảnh.* Nhiều chiều ngữ cảnh là hằng số trong đánh giá này (Bảng 1), và chúng tôi không có ablation tách đóng góp của ngữ cảnh khỏi việc học tốc độ theo từng worker. (8) *Lý thuyết.* Không có bảo đảm regret nào áp dụng cho HG-LinUCB-D như đã cài đặt (Mục 7.4).

### 9.4. Các mối đe dọa đến tính hợp lệ

*Nội tại:* nhiễu giữa các lần chạy trên một host Docker là mối đe dọa chính; thiết kế khối theo hình vuông Latin, kiểm định ghép cặp và một ô làm nóng cho mỗi kịch bản xử lý nó, và mọi khối của mọi kịch bản đều hoàn tất sạch. *Ngoại tại:* một workload, một topo, một quy mô cụm và một dạng nhiễu tổng hợp. *Cấu trúc:* thời gian build 2 sau một build học là số đo chính; một triển khai quan tâm tới build đầu tiên sau thay đổi, hay tới độ trễ đuôi của tác vụ, có thể xếp hạng các bộ lập lịch khác đi.

## 10. Kết luận và hướng phát triển

Chúng tôi đã xây dựng Hybrid-Grid, một hệ biên dịch phân tán hoàn chỉnh bằng Go, và nhận ra bài toán khó nhất của nó là chọn worker cho mỗi tác vụ. Bộ lập lịch học đầu tiên của chúng tôi, HG-LinUCB, thắng LinUCB thuần và P2C trên cụm ổn định, nhưng nghiên cứu đó không xác lập được lợi thế so với LeastLoaded trong giao thức đã thử.

Một cụm dùng chung thường xuyên tạo ra trường hợp khó hơn: một worker rảnh trong mắt bộ lập lịch nhưng thực tế lại chậm. HG-LinUCB-D giải quyết nó bằng cách để mỗi worker quên lịch sử theo đồng hồ của riêng mình. Trong họ kịch bản được chọn, HG-LinUCB-D với γ = 0,80 giảm thời gian build thứ hai 21,7–30,7% so với LeastLoaded và SED, với lợi thế ở mọi khối được đo, và nhật ký cho thấy số lần gán cho worker suy giảm ít hơn hẳn. Các kết quả này ủng hộ việc chọn worker dựa trên kết quả khi có tranh chấp CPU kéo dài và không được khai báo; chúng không chứng minh rằng riêng cơ chế chiết khấu giải thích được khác biệt giữa hai nghiên cứu.

Hướng phát triển đi ra từ các giới hạn ở Mục 9.3. Đồng hồ theo từng worker không bảo đảm quay lại thăm một worker sau khi nó hồi phục, nên **thăm dò lại định kỳ** là bước kế tiếp trực tiếp. Xa hơn là **tự động chọn γ**, chẳng hạn bằng phát hiện điểm thay đổi trên phần dư của từng worker; **so sánh với các baseline theo độ trễ**; và đánh giá trên **cụm máy trạm nhiều host thật** với tải gián đoạn do chủ máy tạo ra.

## Dữ liệu và mã nguồn

Các thí nghiệm dùng commit Hybrid-Grid `04130fdcafb8504b6bafbcd833086911808c03fb`, có mã nguồn và bộ chạy benchmark giống hệt commit đóng băng `5c25935`, và commit abseil-cpp `76bb24329e8bf5f39704eb10d21b9a80befa7c81`. Nhật ký tác vụ thô, metadata của các lượt chạy, các script phân tích và tài liệu đăng ký trước được lưu giữ để tái lập; một kho lưu trữ công khai lâu dài sẽ được cung cấp cùng phiên bản cuối.

## Lời cảm ơn

Các tác giả cảm ơn PGS. TS. Nguyễn Trọng Khánh đã định hướng công trình về bài toán lập lịch — hướng đi định hình toàn bộ bài báo — và đã góp ý qua nhiều bản thảo.

## Tuyên bố về việc sử dụng AI tạo sinh và công nghệ hỗ trợ bởi AI trong quá trình viết

Trong quá trình thực hiện công trình, các tác giả đã dùng trợ lý AI tạo sinh để hỗ trợ phát triển phần mềm — gồm tái cấu trúc mã của hệ thống Hybrid-Grid, cài đặt dashboard thời gian thực và giữ gìn quy trình tích hợp liên tục — và để hỗ trợ biên tập và phân tích dữ liệu cho bản thảo này, gồm soạn các bản sửa, tính lại các thống kê được báo cáo từ nhật ký thô và cải thiện độ rõ ràng của ngôn ngữ. Các tác giả đã rà soát và chỉnh sửa mọi đầu ra có hỗ trợ của AI và chịu hoàn toàn trách nhiệm về nội dung bài báo.

## Tài liệu tham khảo

[1] J. K. Lenstra, D. B. Shmoys, É. Tardos, Approximation algorithms for scheduling unrelated parallel machines, Mathematical Programming 46 (1990) 259–271. doi:10.1007/BF01585745.

[2] R. L. Graham, Bounds on multiprocessing timing anomalies, SIAM Journal on Applied Mathematics 17 (2) (1969) 416–429.

[3] M. Mitzenmacher, The power of two choices in randomized load balancing, IEEE Transactions on Parallel and Distributed Systems 12 (10) (2001) 1094–1104. doi:10.1109/71.963420.

[4] K. Ousterhout, P. Wendell, M. Zaharia, I. Stoica, Sparrow: distributed, low latency scheduling, in: Proceedings of the 24th ACM Symposium on Operating Systems Principles (SOSP), 2013, pp. 69–84. doi:10.1145/2517349.2522716.

[5] H. Topcuoglu, S. Hariri, M.-Y. Wu, Performance-effective and low-complexity task scheduling for heterogeneous computing, IEEE Transactions on Parallel and Distributed Systems 13 (3) (2002) 260–274.

[6] R. S. Sutton, A. G. Barto, Reinforcement Learning: An Introduction, 2nd ed., MIT Press, 2018.

[7] A. Slivkins, Introduction to multi-armed bandits, Foundations and Trends in Machine Learning 12 (1–2) (2019) 1–286. arXiv:1904.07272.

[8] T. Lattimore, C. Szepesvári, Bandit Algorithms, Cambridge University Press, 2020.

[9] L. Li, W. Chu, J. Langford, R. E. Schapire, A contextual-bandit approach to personalized news article recommendation, in: Proceedings of the 19th International Conference on World Wide Web (WWW), 2010, pp. 661–670. doi:10.1145/1772690.1772758.

[10] W. Chu, L. Li, L. Reyzin, R. E. Schapire, Contextual bandits with linear payoff functions, in: Proceedings of the 14th International Conference on Artificial Intelligence and Statistics (AISTATS), 2011, pp. 208–214.

[11] H. Mao, M. Alizadeh, I. Menache, S. Kandula, Resource management with deep reinforcement learning, in: Proceedings of the 15th ACM Workshop on Hot Topics in Networks (HotNets), 2016, pp. 50–56. doi:10.1145/3005745.3005750.

[12] H. Mao, M. Schwarzkopf, S. B. Venkatakrishnan, Z. Meng, M. Alizadeh, Learning scheduling algorithms for data processing clusters, in: Proceedings of ACM SIGCOMM, 2019, pp. 270–288. doi:10.1145/3341302.3342080.

[13] C. Delimitrou, C. Kozyrakis, Quasar: resource-efficient and QoS-aware cluster management, in: Proceedings of the 19th International Conference on Architectural Support for Programming Languages and Operating Systems (ASPLOS), 2014, pp. 127–144. doi:10.1145/2541940.2541941.

[14] E. Cortez, A. Bonde, A. Muzio, M. Russinovich, M. Fontoura, R. Bianchini, Resource Central: understanding and predicting workloads for improved resource management in large cloud platforms, in: Proceedings of the 26th ACM Symposium on Operating Systems Principles (SOSP), 2017, pp. 153–167. doi:10.1145/3132747.3132772.

[15] M. Pool, distcc: a fast, free distributed C/C++ compiler, 2004. https://distcc.github.io/.

[16] P. Auer, N. Cesa-Bianchi, P. Fischer, Finite-time analysis of the multiarmed bandit problem, Machine Learning 47 (2–3) (2002) 235–256.

[17] J. Sherman, W. J. Morrison, Adjustment of an inverse matrix corresponding to a change in one element of a given matrix, The Annals of Mathematical Statistics 21 (1) (1950) 124–127.

[18] F. Wilcoxon, Individual comparisons by ranking methods, Biometrics Bulletin 1 (6) (1945) 80–83.

[19] S. Holm, A simple sequentially rejective multiple test procedure, Scandinavian Journal of Statistics 6 (2) (1979) 65–70.

[20] M. Friedman, The use of ranks to avoid the assumption of normality implicit in the analysis of variance, Journal of the American Statistical Association 32 (200) (1937) 675–701.

[21] N. Cliff, Dominance statistics: ordinal analyses to answer ordinal questions, Psychological Bulletin 114 (3) (1993) 494–509.

[22] Buildbarn: a scalable implementation of the Remote Execution API, 2024. https://github.com/buildbarn/bb-remote-execution.

[23] A. Garivier, E. Moulines, On upper-confidence bound policies for switching bandit problems, in: Algorithmic Learning Theory (ALT 2011), Lecture Notes in Computer Science, vol. 6925, Springer, 2011, pp. 174–188. doi:10.1007/978-3-642-24412-4_16.

[24] Y. Russac, C. Vernade, O. Cappé, Weighted linear bandits for non-stationary environments, in: Advances in Neural Information Processing Systems 32 (NeurIPS), 2019, pp. 12040–12049.

[25] W. C. Cheung, D. Simchi-Levi, R. Zhu, Learning to optimize under non-stationarity, in: Proceedings of the 22nd International Conference on Artificial Intelligence and Statistics (AISTATS), PMLR 89, 2019, pp. 1079–1087.

[26] S. Jenson, R. Oanta, Beyond round robin: load balancing for latency, Linkerd blog, 16 March 2016. https://linkerd.io/2016/03/16/beyond-round-robin-load-balancing-for-latency/.

[27] Tower contributors, tower::load::peak_ewma (module documentation and source), Rust crate tower, accessed 30 October 2026. https://docs.rs/tower/latest/tower/load/peak_ewma/index.html.

[28] L. Suresh, M. Canini, S. Schmid, A. Feldmann, C3: cutting tail latency in cloud data stores via adaptive replica selection, in: 12th USENIX Symposium on Networked Systems Design and Implementation (NSDI), 2015, pp. 513–527.

[29] M. Zaharia, A. Konwinski, A. D. Joseph, R. Katz, I. Stoica, Improving MapReduce performance in heterogeneous environments, in: 8th USENIX Symposium on Operating Systems Design and Implementation (OSDI), 2008, pp. 29–42.

[30] G. Ananthanarayanan, S. Kandula, A. Greenberg, I. Stoica, Y. Lu, B. Saha, E. Harris, Reining in the outliers in Map-Reduce clusters using Mantri, in: 9th USENIX Symposium on Operating Systems Design and Implementation (OSDI), 2010, pp. 265–278.
