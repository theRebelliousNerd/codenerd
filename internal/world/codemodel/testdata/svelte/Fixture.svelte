<script context="module">
  export const version = 1;
</script>
<script>
  let count = 1;
  let items = [1, 2];
  const text = '<ghost>';
</script>
<style>
  .panel { display: grid }
</style>
<!-- <ghost> -->
<section class="panel">
  <header>café  au lait</header>
  <p title="a  b">First</p>
  {#if count}
    <p>Again</p>
  {:else}
    <p>Alternate</p>
  {/if}
  {#each items as item}
    <span>{item}</span>
  {/each}
  <input type="text"><br>
</section>
