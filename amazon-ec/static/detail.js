let currentProduct = null;
let productImages = [];
let currentImageIndex = 0;

document.addEventListener("DOMContentLoaded", () => {
    const urlParams = new URLSearchParams(window.location.search);
    const productId = urlParams.get("id");

    if (!productId) {
        alert("商品IDが指定されていません。");
        window.location.href = "index.html";
        return;
    }

    fetch(`/api/product?id=${productId}`)
        .then(response => {
            if (!response.ok) {
                throw new Error("商品情報の取得に失敗しました。");
            }
            return response.json();
        })
        .then(product => {
            currentProduct = product;

            productImages = Array.isArray(product.image_urls) && product.image_urls.length > 0
                ? product.image_urls
                : (product.image_url ? [product.image_url] : []);
            currentImageIndex = 0;
            renderProductGallery();

            document.getElementById("product-name").innerText = product.name;
            document.getElementById("product-price").innerText =
                `¥${product.price.toLocaleString()}`;

            document.getElementById("order-btn").onclick =
                () => orderDetailProduct(product.id);

            document.getElementById("add-to-cart-btn").onclick =
                () => addToCart();
        })
        .catch(error => {
            console.error(error);
            alert("商品の読み込みに失敗しました。");
        });
});

function renderProductGallery() {
    const image = document.getElementById("product-image");
    if (!image) return;

    // HTML側に #image-thumbnails が無い場合でも自動で生成して挿入する
    let thumbsDiv = document.getElementById("image-thumbnails");
    if (!thumbsDiv) {
        thumbsDiv = document.createElement("div");
        thumbsDiv.id = "image-thumbnails";
        thumbsDiv.className = "image-thumbnails";
        image.insertAdjacentElement("afterend", thumbsDiv);
    }

    if (productImages.length === 0) {
        image.removeAttribute("src");
        image.hidden = true;
        thumbsDiv.hidden = true;
        thumbsDiv.replaceChildren();
        return;
    }

    image.src = productImages[currentImageIndex];
    image.hidden = false;

    if (productImages.length <= 1) {
        thumbsDiv.hidden = true;
        thumbsDiv.replaceChildren();
        return;
    }

    thumbsDiv.hidden = false;
    thumbsDiv.replaceChildren();

    const prevBtn = document.createElement("button");
    prevBtn.type = "button";
    prevBtn.textContent = "◀ 前へ";
    prevBtn.onclick = () => {
        currentImageIndex = (currentImageIndex - 1 + productImages.length) % productImages.length;
        renderProductGallery();
    };
    thumbsDiv.appendChild(prevBtn);

    productImages.forEach((url, idx) => {
        const thumb = document.createElement("img");
        thumb.src = url;
        thumb.alt = `サムネイル ${idx + 1}`;
        thumb.className = "thumbnail-item" + (idx === currentImageIndex ? " active" : "");
        thumb.onclick = () => {
            currentImageIndex = idx;
            renderProductGallery();
        };
        thumbsDiv.appendChild(thumb);
    });

    const nextBtn = document.createElement("button");
    nextBtn.type = "button";
    nextBtn.textContent = "次へ ▶";
    nextBtn.onclick = () => {
        currentImageIndex = (currentImageIndex + 1) % productImages.length;
        renderProductGallery();
    };
    thumbsDiv.appendChild(nextBtn);
}

function addToCart() {
    if (!currentProduct) return;

    const qtyInput = document.getElementById("quantity");
    const quantity = parseInt(qtyInput.value, 10);

    if (isNaN(quantity) || quantity <= 0) {
        alert("正当な数量を入力してください。");
        return;
    }

    let cart = JSON.parse(localStorage.getItem("cart")) || [];
    const existingIndex = cart.findIndex(
        item => item.id === currentProduct.id
    );

    if (existingIndex !== -1) {
        cart[existingIndex].quantity += quantity;
    } else {
        cart.push({
            id: currentProduct.id,
            name: currentProduct.name,
            price: currentProduct.price,
            quantity: quantity
        });
    }

    localStorage.setItem("cart", JSON.stringify(cart));

    const msgDiv = document.getElementById("message");
    msgDiv.innerText = "カートに追加しました";
    msgDiv.style.display = "block";

    setTimeout(() => {
        msgDiv.style.display = "none";
    }, 3000);
}

function orderDetailProduct(productId) {
    const qtyInput = document.getElementById("quantity");
    const quantity = parseInt(qtyInput.value, 10);

    if (isNaN(quantity) || quantity <= 0) {
        alert("正当な数量を入力してください。");
        return;
    }

    const payload = {
        product_id: productId,
        quantity: quantity
    };

    fetch("/api/orders", {
        method: "POST",
        headers: {
            "Content-Type": "application/json"
        },
        body: JSON.stringify(payload)
    })
    .then(response => {
        if (!response.ok) {
            throw new Error("注文処理に失敗しました。");
        }
        return response.json();
    })
    .then(data => {
        if (!Number.isSafeInteger(data.id) || data.id <= 0) {
            throw new Error("注文IDを取得できませんでした。");
        }

        window.location.href = `payment.html?orders=${data.id}`;
    })
    .catch(error => {
        console.error(error);
        alert("注文に失敗しました。");
    });
}