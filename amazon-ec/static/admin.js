"use strict";
let products = [];
let currentImageFilenames = [];
const $ = id => document.getElementById(id);

async function api(path, options = {}) {
    const res = await fetch(path, { credentials: "same-origin", ...options });
    if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
    return res.json();
}

async function init() {
    try {
        const me = await api("/api/me");
        if (!me.is_admin) {
            $("admin-status").textContent = "管理者権限がありません。";
            return;
        }
        $("admin-status").textContent = `管理者：${me.username}`;
        $("admin-panel").hidden = false;
        await load();
    } catch (e) {
        $("admin-status").textContent = "管理者としてログインしてください。";
    }
}

async function load() {
    products = await api("/api/admin/products");
    const body = $("products-body");
    body.replaceChildren();
    for (const p of products) {
        const tr = document.createElement("tr");
        const values = [p.id, "", p.name, `¥${p.price.toLocaleString()}`, p.stock, p.is_active ? "公開" : "非表示", ""];
        for (const v of values) {
            const td = document.createElement("td");
            td.textContent = String(v);
            tr.appendChild(td);
        }
        const urls = Array.isArray(p.image_urls) && p.image_urls.length > 0
            ? p.image_urls
            : (p.image_url ? [p.image_url] : []);
        for (const u of urls) {
            const img = document.createElement("img");
            img.src = u;
            img.alt = "商品画像";
            img.style.marginRight = "4px";
            tr.children[1].appendChild(img);
        }
        if (p.is_active) {
            const edit = document.createElement("button");
            edit.textContent = "変更";
            edit.onclick = () => editProduct(p);
            tr.lastChild.appendChild(edit);

            const hide = document.createElement("button");
            hide.textContent = "非表示";
            hide.onclick = () => hideProduct(p);
            tr.lastChild.appendChild(hide);
        }
        body.appendChild(tr);
    }
}

function renderCurrentImages() {
    const container = $("image-current");
    container.replaceChildren();
    if (currentImageFilenames.length === 0) {
        container.textContent = "登録済み画像：なし（最大3枚まで登録可能）";
        return;
    }
    const title = document.createElement("p");
    title.textContent = `登録済み画像（${currentImageFilenames.length}/3枚）：`;
    container.appendChild(title);

    currentImageFilenames.forEach((fn, index) => {
        const item = document.createElement("div");
        item.style.display = "inline-block";
        item.style.marginRight = "10px";
        item.style.textAlign = "center";

        const img = document.createElement("img");
        img.src = `/uploads/${encodeURIComponent(fn)}`;
        img.alt = `画像${index + 1}`;
        img.style.maxWidth = "80px";
        img.style.maxHeight = "70px";
        img.style.display = "block";

        const delBtn = document.createElement("button");
        delBtn.type = "button";
        delBtn.textContent = "削除";
        delBtn.onclick = () => {
            currentImageFilenames.splice(index, 1);
            renderCurrentImages();
        };

        item.appendChild(img);
        item.appendChild(delBtn);
        container.appendChild(item);
    });
}

function editProduct(p) {
    $("edit-id").value = p.id;
    $("name").value = p.name;
    $("price").value = p.price;
    $("stock").value = p.stock;
    $("image").value = "";
    currentImageFilenames = Array.isArray(p.image_filenames) && p.image_filenames.length > 0
        ? [...p.image_filenames]
        : (p.image_filename ? [p.image_filename] : []);
    renderCurrentImages();
    $("form-title").textContent = `商品変更（ID ${p.id}）`;
    window.scrollTo(0, 0);
}

function resetForm() {
    $("product-form").reset();
    $("edit-id").value = "";
    currentImageFilenames = [];
    renderCurrentImages();
    $("form-title").textContent = "商品登録";
}

async function hideProduct(p) {
    if (!confirm(`「${p.name}」を非表示にしますか？`)) return;
    try {
        await api(`/api/admin/product?id=${p.id}`, { method: "DELETE" });
        await load();
    } catch (e) {
        alert(e.message);
    }
}

async function save(e) {
    e.preventDefault();
    const id = $("edit-id").value;
    const files = Array.from($("image").files || []);

    if (currentImageFilenames.length + files.length > 3) {
        alert(`画像は1商品につき最大3枚までです（現在 ${currentImageFilenames.length} 枚登録済み、新規 ${files.length} 枚選択中）。`);
        return;
    }

    try {
        const updatedFilenames = [...currentImageFilenames];
        for (const file of files) {
            const fd = new FormData();
            fd.append("image", file);
            const upload = await api("/api/admin/upload", { method: "POST", body: fd });
            updatedFilenames.push(upload.image_filename);
        }

        const payload = {
            name: $("name").value.trim(),
            price: Number($("price").value),
            stock: Number($("stock").value),
            image_filename: updatedFilenames[0] || "",
            image_filenames: updatedFilenames
        };
        await api(id ? `/api/admin/product?id=${id}` : "/api/admin/products", {
            method: id ? "PUT" : "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload)
        });
        resetForm();
        await load();
        alert("保存しました");
    } catch (err) {
        alert("保存できませんでした：" + err.message);
    }
}

$("product-form").addEventListener("submit", save);
$("reset-btn").addEventListener("click", resetForm);
resetForm();
init();