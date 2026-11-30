<script setup>
import PublicLayout from './PublicLayout.vue'
</script>

<template>
  <PublicLayout
    eyebrow="自托管 · 闲鱼售卖统计"
    title="把每一笔闲鱼生意的真实利润算清楚"
    intro="鱼助手是一款自己部署的闲鱼经营账本：自动同步订单，分摊进货与联单成本，把运费、平台服务费和真实利润一笔笔算清。数据只在你的服务器。"
  >
    <template #hero>
      <div class="about-actions">
        <a class="public-action primary" href="/">进入经营账本</a>
        <a class="public-action" href="#features">了解功能</a>
      </div>
    </template>

    <article class="public-card">
      <h2 id="features">为什么需要单独算利润</h2>
      <p>闲鱼成交价并不等于到手收入。买进价、买运费、卖运费、软件服务费、无忧卖费用，都会被一层层吃掉利润。多件同款、联单分摊、寄卖代采，更让「这笔到底赚了多少」变成一笔糊涂账。</p>
      <p>鱼助手把这些成本逐项记录、自动分摊，让你在每一个视角看到的都是同一个真实利润数字。</p>

      <div class="about-grid">
        <section class="about-item">
          <h3>自动同步订单</h3>
          <p>扫码绑定闲鱼账号，一键拉取买卖订单，按订单号自动配对同一笔交易。支持多店铺分别管理，数据互不串扰。</p>
        </section>
        <section class="about-item">
          <h3>成本分摊</h3>
          <p>买运费按件分摊到单件成本；多笔买进与卖出归入联单后，按成交价占比自动分摊，避免重复计成本或漏算。</p>
        </section>
        <section class="about-item">
          <h3>真实利润</h3>
          <p>收入取成交价，成本含买价、双向运费、平台服务费与无忧卖费。卖单预览与落库口径一致，不再出现「列表亏、统计赚」。</p>
        </section>
        <section class="about-item">
          <h3>截图识别录入</h3>
          <p>上传闲鱼订单截图，本地 OCR 或视觉大模型自动识别商品、价格、昵称等字段；手机系统分享也能直接送到录入窗口。</p>
        </section>
        <section class="about-item">
          <h3>经营分析</h3>
          <p>利润趋势、品类与货物来源分布、滞销超期提醒、定价速算与周报月报，帮你发现低利润订单和在库风险。</p>
        </section>
        <section class="about-item">
          <h3>数据自主</h3>
          <p>基于 SQLite 自托管，支持自动备份、对账、Excel 导出与随时迁移。可装成 PWA 像 App 一样打开，离线也能查看已缓存数据。</p>
        </section>
      </div>
    </article>

    <article class="public-card">
      <h2 id="deploy">部署与隐私</h2>
      <p>鱼助手以单个可执行文件运行，Windows 本机双击即用，Linux 服务器可配合 systemd 常驻。应用数据、登录态与备份全部留在你自己的机器上，不上传第三方。</p>
      <p>关于数据收集与第三方服务的完整说明，请阅读<a href="/privacy">隐私政策</a>；使用规则见<a href="/terms">服务条款</a>。</p>
    </article>

    <article class="public-card about-cta">
      <h2>开始算清你的闲鱼利润</h2>
      <p>打开应用，先建店铺，再同步或录入第一笔交易。</p>
      <a class="public-action primary" href="/">进入经营账本</a>
    </article>
  </PublicLayout>
</template>
