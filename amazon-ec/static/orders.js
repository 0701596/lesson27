document.addEventListener("DOMContentLoaded", () => {
    loadOrders();
});

function formatDateTime(raw) {
    if (!raw) return "-";
    // SQLiteの "YYYY-MM-DD HH:MM:SS" や RFC3339 文字列をパースして YYYY/MM/DD HH:mm に整形
    const normalized = raw.includes("T") ? raw : raw.replace(" ", "T") + "Z";
    const d = new Date(normalized);
    if (isNaN(d.getTime())) {
        return raw;
    }
    const yyyy = d.getFullYear();
    const mm = String(d.getMonth() + 1).padStart(2, "0");
    const dd = String(d.getDate()).padStart(2, "0");
    const hh = String(d.getHours()).padStart(2, "0");
    const min = String(d.getMinutes()).padStart(2, "0");
    return `${yyyy}/${mm}/${dd} ${hh}:${min}`;
}

async function loadOrders() {
    const tbody = document.getElementById("order-items");
    try {
        const me = await fetch("/api/me");
        if (!me.ok) {
            tbody.innerHTML = '<tr><td colspan="7">自分の注文履歴を見るにはログインしてください。<a href="login.html">ログイン</a></td></tr>';
            return;
        }
        const response = await fetch("/api/orders");
        if (!response.ok) throw new Error("注文履歴の取得に失敗しました。");
        const orders = await response.json();
        tbody.textContent = "";
        if (!orders.length) {
            tbody.innerHTML = '<tr><td colspan="7">自分の注文履歴はありません。</td></tr>';
            return;
        }
        for (const item of orders) {
            const row = document.createElement("tr");
            const values = [
                formatDateTime(item.created_at),
                item.product_name,
                `¥${item.price.toLocaleString()}`,
                String(item.quantity),
                `¥${(item.price * item.quantity).toLocaleString()}`,
                item.shipping_status
            ];
            for (const value of values) {
                const cell = document.createElement("td");
                cell.textContent = value;
                row.appendChild(cell);
            }

            // 操作列（決済・キャンセル・返品申請ボタン）
            const actionCell = document.createElement("td");
            let hasAction = false;

            if (item.payment_status !== "paid" && item.shipping_status !== "キャンセル済み") {
                const payBtn = document.createElement("button");
                payBtn.type = "button";
                payBtn.textContent = "決済";
                payBtn.onclick = () => {
                    window.location.href = `payment.html?orders=${item.id}`;
                };
                actionCell.appendChild(payBtn);
                hasAction = true;
            }

            if (item.shipping_status === "受付") {
                const cancelBtn = document.createElement("button");
                cancelBtn.type = "button";
                cancelBtn.textContent = "キャンセル";
                cancelBtn.style.marginLeft = hasAction ? "6px" : "0";
                cancelBtn.onclick = async () => {
                    if (!confirm(`注文「${item.product_name}」をキャンセルしますか？`)) return;
                    try {
                        const res = await fetch("/api/orders/cancel", {
                            method: "POST",
                            headers: { "Content-Type": "application/json" },
                            body: JSON.stringify({ order_id: item.id })
                        });
                        if (!res.ok) throw new Error(await res.text());
                        alert("注文をキャンセルしました。");
                        await loadOrders();
                    } catch (e) {
                        alert("キャンセルに失敗しました: " + e.message);
                    }
                };
                actionCell.appendChild(cancelBtn);
                hasAction = true;
            }

            if (item.shipping_status === "発送済み") {
                const returnBtn = document.createElement("button");
                returnBtn.type = "button";
                returnBtn.textContent = "返品申請";
                returnBtn.onclick = async () => {
                    if (!confirm(`注文「${item.product_name}」の返品申請を行いますか？`)) return;
                    try {
                        const res = await fetch("/api/orders/return", {
                            method: "POST",
                            headers: { "Content-Type": "application/json" },
                            body: JSON.stringify({ order_id: item.id })
                        });
                        if (!res.ok) throw new Error(await res.text());
                        alert("返品申請を受け付けました。");
                        await loadOrders();
                    } catch (e) {
                        alert("返品申請に失敗しました: " + e.message);
                    }
                };
                actionCell.appendChild(returnBtn);
                hasAction = true;
            }

            if (!hasAction) {
                actionCell.textContent = "－";
            }

            row.appendChild(actionCell);
            tbody.appendChild(row);
        }
    } catch (error) {
        console.error(error);
        tbody.innerHTML = '<tr><td colspan="7">注文履歴の取得に失敗しました。</td></tr>';
    }
}