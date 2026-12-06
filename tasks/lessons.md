# Lições

- Antes de publicar portas no docker-compose, verificar ocupação (`ss -ltnp`): o usuário roda outros projetos em 8081–8083. Usar faixas altas (1808x) e bind em 127.0.0.1.
- Em explicações/documentação, sempre colocar teoria e trecho real de código lado a lado (com caminho do arquivo).
- Chrome headless não avança transições CSS com --virtual-time-budget: para validar screenshots de animações, desligar `transition` na cópia de teste.
