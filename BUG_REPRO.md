# Bug Reproduction

## 包的性质

当前 test_model_fix 保存的是被测模型修复后的结果源码，不是初始含 Bug 源码。要复现原始缺陷，必须检出下面固定的 parent SHA；不要在当前修复结果源码上期待重新出现修复前失败。生成系统使用的可信验证补丁和完整验证日志仅在本地留存，不提交到结果分支。

## 问题现象

调度员确认超卖之后，10% 的超卖舱位还是订不到，帮我修掉。

现象：

1. 运力 10、超卖比例 10% 的高峰窗口，前 10 笔锁舱都正常。第 11 笔返回 409 进等待队列，这一步本身没错，但提示只有 slot at capacity; added to waitlist，完全没提到需要调度员二次确认超卖，客服看不出来该找谁审。
2. 调度员 POST /api/slots/{id}/confirm-oversell 返回 200 之后，再来的锁舱请求还是 409 进等待队列，slot 的 booked 一直停在 10。按规则确认超卖后应该还能再放 1 笔、订到 11。
3. 运力 30 的窗口同样：确认超卖后本该还能再放 3 笔、订到 33，实际一笔也放不进去。
4. 不确认超卖时的行为是对的：只能订到基础运力，多出来的进等待队列。
5. 高峰期货主一直在催超卖名额，运营那边确认过窗口的超卖比例配置就是 0.1，没人改过。

复现：建一个运力 10、超卖比例 0.1 的窗口和同运力的舱位，锁满 10 笔，第 11 笔看返回的提示；然后确认超卖，再锁一笔，看是否成功、booked 是否变成 11。

期望行为：
- 未确认超卖时，可订运力就是基础运力；
- 调度员确认超卖后，可订运力 = 基础运力 + 基础运力 × 超卖比例（10% 超卖：运力 10 → 11，运力 30 → 33），超出后才继续进等待队列；
- 基础运力已满而超卖尚未确认时，锁舱结果要明确说明需要超卖确认，而不是只说舱位已满。

仓库里已有的测试能覆盖到这个行为。修完请保证 go test -timeout=120s -count=1 ./... 全绿。

## 含 Bug 版本

- 仓库：11DingKing/goa1047b-t008-02
- 仓库地址：https://github.com/11DingKing/goa1047b-t008-02.git
- parent SHA：2d7040c1b5f39fcacf63dc06d6f91c10db59536d

## 复现步骤

```bash
git clone -- https://github.com/11DingKing/goa1047b-t008-02.git bug-repro
cd bug-repro
git checkout --detach 2d7040c1b5f39fcacf63dc06d6f91c10db59536d
go test -timeout=120s ./internal/transport/ -run "TestHTTP_OversellConfirmationGrantsTenPercentHeadroom|TestHTTP_OversellHeadroomScalesWithWindowCapacity|TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable" -count=1 -v
```

## 双架构完整错误信息

### linux/amd64

- 容器内复现预期退出码：1
- 容器内复现实际退出码：1

stdout：

```text
$ go test -timeout=120s ./internal/transport/ -run "TestHTTP_OversellConfirmationGrantsTenPercentHeadroom|TestHTTP_OversellHeadroomScalesWithWindowCapacity|TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable" -count=1 -v
=== RUN   TestHTTP_OversellConfirmationGrantsTenPercentHeadroom
    oversell_capacity_test.go:116: lock req-11: message = "slot at capacity; added to waitlist", want it to state that oversell confirmation is required
--- FAIL: TestHTTP_OversellConfirmationGrantsTenPercentHeadroom (0.14s)
=== RUN   TestHTTP_OversellHeadroomScalesWithWindowCapacity
    oversell_capacity_test.go:167: lock req-1: message = "slot at capacity; added to waitlist", want it to state that oversell confirmation is required
--- FAIL: TestHTTP_OversellHeadroomScalesWithWindowCapacity (0.01s)
=== RUN   TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable
--- PASS: TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable (0.04s)
FAIL
FAIL	github.com/arctic-express/scheduler/internal/transport	0.233s
FAIL

```

stderr：

```text
(empty)
```

### linux/arm64

- 容器内复现预期退出码：1
- 容器内复现实际退出码：1

stdout：

```text
$ go test -timeout=120s ./internal/transport/ -run "TestHTTP_OversellConfirmationGrantsTenPercentHeadroom|TestHTTP_OversellHeadroomScalesWithWindowCapacity|TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable" -count=1 -v
=== RUN   TestHTTP_OversellConfirmationGrantsTenPercentHeadroom
    oversell_capacity_test.go:116: lock req-11: message = "slot at capacity; added to waitlist", want it to state that oversell confirmation is required
--- FAIL: TestHTTP_OversellConfirmationGrantsTenPercentHeadroom (0.13s)
=== RUN   TestHTTP_OversellHeadroomScalesWithWindowCapacity
    oversell_capacity_test.go:167: lock req-1: message = "slot at capacity; added to waitlist", want it to state that oversell confirmation is required
--- FAIL: TestHTTP_OversellHeadroomScalesWithWindowCapacity (0.01s)
=== RUN   TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable
--- PASS: TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable (0.05s)
FAIL
FAIL	github.com/arctic-express/scheduler/internal/transport	0.190s
FAIL

```

stderr：

```text
(empty)
```

## 通过条件

通过标准（bugfix）：
1. 定向复现命令在修复后全部通过：
   go test -timeout=120s ./internal/transport/ -run 'TestHTTP_OversellConfirmationGrantsTenPercentHeadroom|TestHTTP_OversellHeadroomScalesWithWindowCapacity|TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable' -count=1 -v
2. 全量回归通过：go test -timeout=120s -count=1 ./...（本仓库全量可跑，未做范围收敛）
3. go build ./... 与 go vet ./... 均为 exit 0
4. linux/amd64 与 linux/arm64 两个架构下上述命令均通过
5. 断言的是公开 HTTP 行为：/api/slots/{id}/lock 的状态码、success、queue_position 与 message，/api/slots/{id}/confirm-oversell 的结果，以及舱位的 booked 计数在运力 10 与运力 30 两种配置下的最终取值
6. 不得通过修改或跳过测试、放宽断言使结果变绿
